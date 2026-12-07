//go:build simroundtrip

// Simulator round trip for a manager-generated cluster bundle.
//
// It proves that a bundle produced by the manager's cluster phase loads in the
// simulator and is useful for debugging Rancher:
//
//  1. write a synthetic "source" bundle that looks like a Rancher management
//     cluster (Rancher/Fleet/CAPI CRDs, pods with logs, node zips, planted
//     fake credentials),
//  2. start simulator A on it,
//  3. run the manager's cluster phase (setCollectionDefaults +
//     Cluster.GenerateClusterBundle) against simulator A's API server,
//  4. copy the source node zips into the generated bundle, stop simulator A,
//  5. load the generated bundle into simulator B and check it with kubectl,
//  6. stop simulator B.
//
// It also re-collects once with a broken aggregated APIService registered in
// simulator A, to prove partial discovery is tolerated.
//
// Run (each simulator picks free ports and writes them into its kubeconfig,
// so a local cluster on 6443 does not matter):
//
//	go build -o bin/support-bundle-kit .
//	SIM_RT_DIR=/some/empty/dir go test -tags simroundtrip ./pkg/manager/ \
//	    -run TestSimRoundTrip -count=1 -v -timeout 30m
//
// Environment:
//
//	SIM_RT_DIR        work dir for the source/generated bundles and sim homes (required)
//	SIM_RT_BIN        simulator binary (default <repo>/bin/support-bundle-kit)
//	SIM_RT_KUBECTL    kubectl binary (default kubectl from PATH)
//
// TestCollectClusterBundle runs only step 3 against any reachable API server:
//
//	SIM_RT_KUBECONFIG=<kubeconfig> SIM_RT_OUT=<dir> go test -tags simroundtrip \
//	    ./pkg/manager/ -run TestCollectClusterBundle -count=1 -v
package manager

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	rtPodNamespace = "cattle-system"
	fakeToken      = "FAKE-TOKEN-123"
	fakeSecret     = "FAKE-SECRET-456"
	fakeHelm       = "FAKE-HELM-789"
	bigInt         = int64(9223372036854775807)
	nodeInfoNS     = "support-bundle-node-info"
)

// rtNamespaces are passed to the manager, as the Rancher UI extension does.
var rtNamespaces = []string{
	"cattle-system", "fleet-default", "fleet-local", "cattle-fleet-system",
	"kube-system", "cattle-provisioning-capi-system", "c-m-abc12345",
}

// ---------------------------------------------------------------- collection

// collectClusterBundle runs the manager's cluster phase against kubeconfig and
// returns the bundle dir and the content of bundleGenerationError.log.
func collectClusterBundle(t *testing.T, kubeconfig, outDir string) (string, string) {
	t.Helper()
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	require.NoError(t, err)

	m := &SupportBundleManager{
		Namespaces:   append([]string{}, rtNamespaces...),
		BundleName:   "sim-roundtrip",
		PodNamespace: rtPodNamespace,
		// The simulator's own bookkeeping types exist only because the
		// source cluster is a simulator; a real cluster has none. Events are
		// collected once, as the standalone manifest does.
		ExcludeResourceList: []string{"failedobjects.supportbundlekit.io", "nodeconfigs.supportbundlekit.io", "events.events.k8s.io"},
		// the options of the standalone manifest
		Redact:                    true,
		ExcludeRancherCredentials: true,
		InitContainerLogs:         true,
	}
	m.setCollectionDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.context = ctx
	require.NoError(t, m.initClientsForConfig(cfg))

	bundleDir := filepath.Join(outDir, "bundle")
	require.NoError(t, os.RemoveAll(bundleDir))
	require.NoError(t, os.MkdirAll(bundleDir, 0o755))
	start := time.Now()
	name, err := NewCluster(ctx, m).GenerateClusterBundle(bundleDir)
	require.NoError(t, err)
	t.Logf("cluster phase finished in %s (bundle file name would be %s)", time.Since(start).Round(time.Millisecond), name)

	errLog, err := os.ReadFile(filepath.Join(bundleDir, "bundleGenerationError.log"))
	require.NoError(t, err)
	return bundleDir, string(errLog)
}

func TestCollectClusterBundle(t *testing.T) {
	kc, out := os.Getenv("SIM_RT_KUBECONFIG"), os.Getenv("SIM_RT_OUT")
	if kc == "" || out == "" {
		t.Skip("set SIM_RT_KUBECONFIG and SIM_RT_OUT")
	}
	dir, errLog := collectClusterBundle(t, kc, out)
	t.Logf("bundle written to %s\nbundleGenerationError.log:\n%s", dir, errLog)
}

// ----------------------------------------------------------------- round trip

func TestSimRoundTrip(t *testing.T) {
	work := os.Getenv("SIM_RT_DIR")
	if work == "" {
		t.Skip("set SIM_RT_DIR")
	}
	work, err := filepath.Abs(work)
	require.NoError(t, err)
	bin := os.Getenv("SIM_RT_BIN")
	if bin == "" {
		bin, err = filepath.Abs("../../bin/support-bundle-kit")
		require.NoError(t, err)
	}
	require.FileExists(t, bin, "build it with: go build -o bin/support-bundle-kit .")
	kubectl := os.Getenv("SIM_RT_KUBECTL")
	if kubectl == "" {
		kubectl = "kubectl"
	}
	_, err = exec.LookPath(kubectl)
	require.NoError(t, err, "kubectl is required")

	srcDir := filepath.Join(work, "source")
	genDir := filepath.Join(work, "generated")
	gen2Dir := filepath.Join(work, "generated-broken-apiservice")
	homeA := filepath.Join(work, "sim-a")
	homeB := filepath.Join(work, "sim-b")
	for _, d := range []string{srcDir, genDir, gen2Dir, homeA, homeB} {
		require.NoError(t, os.RemoveAll(d))
	}

	// 1. source bundle
	writeSourceBundle(t, srcDir)
	srcHits := grepTree(t, srcDir, plantedNeedles())
	require.NotEmpty(t, srcHits, "the source bundle must contain the planted fake credentials")

	// 2. simulator A
	simA := startSim(t, bin, srcDir, homeA, filepath.Join(work, "sim-a.log"), kubectl)
	kcA := filepath.Join(homeA, "admin.kubeconfig")
	srcFailed := failedObjects(t, kubectl, kcA)
	t.Logf("simulator A failed objects (source bundle): %d", len(srcFailed))
	for _, f := range srcFailed {
		t.Logf("  A failed: %v", f)
		assert.NotContains(t, fmt.Sprint(f), "rancher-abc.nulltime", "a real null eventTime must load")
	}
	// A live kubelet-style core Event (no eventTime, empty reportingComponent),
	// created directly so it reaches the manager exactly as a real cluster
	// serves it rather than after the simulator's own event cleanup.
	evFile := filepath.Join(work, "live-event.json")
	require.NoError(t, os.WriteFile(evFile, []byte(`{"apiVersion":"v1","kind":"Event",
"metadata":{"name":"rancher-abc.unhealthy","namespace":"cattle-system"},
"involvedObject":{"apiVersion":"v1","kind":"Pod","name":"rancher-abc","namespace":"cattle-system"},
"reason":"Unhealthy","message":"Readiness probe failed","type":"Warning","count":7,
"firstTimestamp":"2026-12-01T10:00:00Z","lastTimestamp":"2026-12-01T10:05:00Z",
"source":{"component":"kubelet","host":"node1"},"reportingComponent":"","reportingInstance":""}`), 0o644))
	out, err := runKubectl(kubectl, kcA, "create", "-f", evFile)
	require.NoError(t, err, out)

	// 3. manager cluster phase against simulator A
	bundleDir, errLog := collectClusterBundle(t, kcA, genDir)
	t.Logf("bundleGenerationError.log (clean run):\n%s", errLog)

	// 3b. broken aggregated APIService, collect again
	brokenErrLog, brokenBundleDir := collectWithBrokenAPIService(t, kubectl, kcA, gen2Dir)

	// 4. node zips come from agents, not from the cluster phase
	copyDir(t, filepath.Join(srcDir, "nodes"), filepath.Join(bundleDir, "nodes"))
	simA.stop(t)

	// static checks on the generated bundle
	t.Run("bundle/no-planted-credentials", func(t *testing.T) {
		hits := grepTree(t, bundleDir, plantedNeedles())
		assert.Empty(t, hits, "planted fake credentials leaked into the generated bundle")
		hits = grepTree(t, brokenBundleDir, plantedNeedles())
		assert.Empty(t, hits, "planted fake credentials leaked into the second generated bundle")
	})
	t.Run("bundle/no-token-or-secret-yamls", func(t *testing.T) {
		for _, f := range listFiles(t, bundleDir) {
			assert.NotContains(t, f, "management.cattle.io/v3/tokens.yaml")
			assert.False(t, strings.HasSuffix(f, "/v1/secrets.yaml"), "secrets collected: %s", f)
		}
	})
	t.Run("bundle/pod-logs-collected", func(t *testing.T) {
		assertFileContains(t, filepath.Join(bundleDir, "logs/cattle-system/rancher-abc/rancher.log"), "current rancher log line")
		assertFileContains(t, filepath.Join(bundleDir, "logs/cattle-system/rancher-abc/rancher.log.1"), "previous rancher log line")
		assertFileContains(t, filepath.Join(bundleDir, "logs/cattle-system/rancher-abc/copy-config.log"), "init container log line")
	})
	t.Run("bundle/partial-discovery-still-writes-yamls", func(t *testing.T) {
		t.Logf("bundleGenerationError.log with broken APIService:\n%s", brokenErrLog)
		assert.FileExists(t, filepath.Join(brokenBundleDir, "yamls/cluster/v1/namespaces.yaml"))
		assert.FileExists(t, filepath.Join(brokenBundleDir, "yamls/cluster/v1/nodes.yaml"))
		assert.FileExists(t, filepath.Join(brokenBundleDir, "yamls/namespaced/cattle-system/v1/configmaps.yaml"))
		assert.FileExists(t, filepath.Join(brokenBundleDir, "yamls/namespaced/fleet-default/provisioning.cattle.io/v1/clusters.yaml"))
	})

	// 5. simulator B on the generated bundle
	simB := startSim(t, bin, bundleDir, homeB, filepath.Join(work, "sim-b.log"), kubectl)
	kcB := filepath.Join(homeB, "admin.kubeconfig")
	k := func(args ...string) (string, error) { return runKubectl(kubectl, kcB, args...) }

	t.Run("simB/namespaces", func(t *testing.T) {
		out, err := k("get", "ns", "-o", "name")
		require.NoError(t, err, out)
		for _, ns := range rtNamespaces {
			assert.Contains(t, out, "namespace/"+ns+"\n")
		}
	})
	t.Run("simB/nodes", func(t *testing.T) {
		out, err := k("get", "nodes", "-o", "jsonpath={range .items[*]}{.metadata.name} {.status.addresses[0].address}{\"\\n\"}{end}")
		require.NoError(t, err, out)
		assert.Contains(t, out, "node1 10.0.0.5")
		assert.Contains(t, out, "node2 10.0.0.6")
	})
	t.Run("simB/pods", func(t *testing.T) {
		out, err := k("get", "pods", "-A", "-o", "name")
		require.NoError(t, err, out)
		assert.Contains(t, out, "pod/rancher-abc")
		assert.Contains(t, out, "pod/capi-controller-manager-xyz")
		assert.Contains(t, out, "pod/fleet-controller-xyz")
		// status survives, so "kubectl get pods" shows restarts and phase
		st, err := k("-n", "cattle-system", "get", "pod", "rancher-abc", "-o",
			`jsonpath={.status.phase} {.status.containerStatuses[0].restartCount}`)
		assert.NoError(t, err, st)
		assert.Equal(t, "Running 2", st)
	})
	t.Run("simB/logs", func(t *testing.T) {
		out, err := k("-n", "cattle-system", "logs", "rancher-abc", "-c", "rancher")
		assert.NoError(t, err, out)
		assert.Contains(t, out, "current rancher log line")
	})
	t.Run("simB/logs-previous", func(t *testing.T) {
		out, err := k("-n", "cattle-system", "logs", "rancher-abc", "-c", "rancher", "--previous")
		assert.NoError(t, err, out)
		assert.Contains(t, out, "previous rancher log line")
	})
	t.Run("simB/logs-init-container", func(t *testing.T) {
		out, err := k("-n", "cattle-system", "logs", "rancher-abc", "-c", "copy-config")
		assert.NoError(t, err, out)
		assert.Contains(t, out, "init container log line")
	})
	for container, want := range map[string]string{
		"kernel":         "kernel current boot",
		"kernel-1":       "kernel previous boot",
		"networkmanager": "networkmanager line",
		"rke2-server":    "rke2-server line",
	} {
		container, want := container, want
		t.Run("simB/node-logs/"+container, func(t *testing.T) {
			out, err := k("-n", nodeInfoNS, "logs", "node1", "-c", container)
			assert.NoError(t, err, out)
			assert.Contains(t, out, want)
		})
	}
	t.Run("simB/rancher-crs", func(t *testing.T) {
		for _, c := range [][]string{
			{"get", "clusters.provisioning.cattle.io", "-n", "fleet-default", "abc", "-o", "name"},
			{"get", "machines.cluster.x-k8s.io", "-n", "fleet-default", "abc-pool1-xyz", "-o", "name"},
			{"get", "settings.management.cattle.io", "server-url", "-o", "jsonpath={.value}"},
			{"get", "clusters.management.cattle.io", "c-m-abc12345", "-o", "name"},
			{"get", "bundles.fleet.cattle.io", "-n", "fleet-local", "fleet-agent-local", "-o", "name"},
			{"get", "helmchartconfigs.helm.cattle.io", "-n", "kube-system", "rke2-ingress-nginx", "-o", "name"},
		} {
			out, err := k(c...)
			assert.NoError(t, err, "%v: %s", c, out)
		}
		out, _ := k("get", "settings.management.cattle.io", "server-url", "-o", "jsonpath={.value}")
		assert.Equal(t, "https://rancher.example.test", out)
	})
	t.Run("simB/failedobjects", func(t *testing.T) {
		failed := failedObjects(t, kubectl, kcB)
		for _, f := range failed {
			t.Logf("  B failed: %v", f)
		}
		assert.Empty(t, failed, "objects of the generated bundle failed to load")
	})
	t.Run("simB/configmap-values", func(t *testing.T) {
		obj := getJSON(t, k, "-n", "cattle-system", "get", "cm", "rancher-config")
		data, _ := obj["data"].(map[string]interface{})
		require.NotNil(t, data, "configmap has no data: %v", obj)
		v, ok := data["empty"]
		assert.True(t, ok, "empty key lost")
		assert.Equal(t, "", v)
		assert.Equal(t, `--foo="bar"`, data["args"])
	})
	t.Run("simB/clusterrole-core-apigroup", func(t *testing.T) {
		obj := getJSON(t, k, "get", "clusterrole", "rt-reader")
		rules, _ := obj["rules"].([]interface{})
		require.Len(t, rules, 1)
		groups := rules[0].(map[string]interface{})["apiGroups"]
		assert.Equal(t, []interface{}{""}, groups)
	})
	t.Run("simB/big-integer", func(t *testing.T) {
		obj := getJSON(t, k, "-n", "fleet-default", "get", "clusters.provisioning.cattle.io", "abc")
		spec, _ := obj["spec"].(map[string]interface{})
		require.NotNil(t, spec)
		assert.Equal(t, json.Number(fmt.Sprint(bigInt)), spec["bigNumber"])
	})
	t.Run("simB/credentials-absent", func(t *testing.T) {
		out, err := k("get", "tokens.management.cattle.io", "-o", "name")
		assert.NoError(t, err, out)
		assert.Empty(t, strings.TrimSpace(out), "tokens loaded into simulator B")
		out, err = k("get", "secrets", "-A", "-o", "name")
		assert.NoError(t, err, out)
		assert.NotContains(t, out, "tls-rancher-internal")
		out, err = k("-n", "kube-system", "get", "helmchartconfigs.helm.cattle.io", "rke2-ingress-nginx", "-o", "jsonpath={.spec.valuesContent}")
		assert.NoError(t, err, out)
		assert.Equal(t, "***", out)
	})
	t.Run("simB/events", func(t *testing.T) {
		out, err := k("-n", "cattle-system", "get", "events", "-o", "jsonpath={range .items[*]}{.metadata.name} {.reason}{\"\\n\"}{end}")
		assert.NoError(t, err, out)
		assert.Contains(t, out, "rancher-abc.backoff BackOff")
		assert.Contains(t, out, "rancher-abc.pulled Pulled")
		assert.Contains(t, out, "rancher-abc.unhealthy Unhealthy", "live event with empty reportingComponent")
		assert.Contains(t, out, "rancher-abc.nulltime Killing", "source event with a real null eventTime")
		// the legacy debugging fields survive both loads and the collection
		legacy := `jsonpath=count={.count} first={.firstTimestamp} last={.lastTimestamp} source={.source.component}/{.source.host}`
		for name, want := range map[string]string{
			"rancher-abc.unhealthy": "count=7 first=2026-12-01T10:00:00Z last=2026-12-01T10:05:00Z source=kubelet/node1",
			"rancher-abc.backoff":   "count=3 first=" + rtTS + " last=" + rtTS + " source=kubelet/node1",
			"rancher-abc.nulltime":  "count=5 first=" + rtTS + " last=" + rtTS + " source=kubelet/node1",
		} {
			ev, err := k("-n", "cattle-system", "get", "event", name, "-o", legacy)
			assert.NoError(t, err, ev)
			assert.Equal(t, want, ev, name)
		}
		// one copy per event: events.k8s.io is not collected
		_, err = os.Stat(filepath.Join(bundleDir, "yamls/namespaced/cattle-system/events.k8s.io"))
		assert.True(t, os.IsNotExist(err), "events.k8s.io duplicates are not collected")
	})

	// 6. stop simulator B
	simB.stop(t)
}

// collectWithBrokenAPIService registers an aggregated APIService whose
// backing service does not exist and runs the cluster phase again.
func collectWithBrokenAPIService(t *testing.T, kubectl, kc, outDir string) (string, string) {
	t.Helper()
	manifest := `{"apiVersion":"apiregistration.k8s.io/v1","kind":"APIService","metadata":{"name":"v1beta1.metrics.k8s.io"},
"spec":{"group":"metrics.k8s.io","version":"v1beta1","service":{"name":"metrics-server","namespace":"kube-system","port":443},
"insecureSkipTLSVerify":true,"groupPriorityMinimum":100,"versionPriority":100}}`
	f := filepath.Join(outDir, "apiservice.json")
	require.NoError(t, os.MkdirAll(outDir, 0o755))
	require.NoError(t, os.WriteFile(f, []byte(manifest), 0o644))
	out, err := runKubectl(kubectl, kc, "apply", "-f", f)
	require.NoError(t, err, out)
	defer func() { _, _ = runKubectl(kubectl, kc, "delete", "apiservice", "v1beta1.metrics.k8s.io") }()

	// wait until the aggregator has judged it unavailable
	deadline := time.Now().Add(60 * time.Second)
	for {
		st, _ := runKubectl(kubectl, kc, "get", "apiservice", "v1beta1.metrics.k8s.io",
			"-o", `jsonpath={.status.conditions[?(@.type=="Available")].status}`)
		if st == "False" || time.Now().After(deadline) {
			t.Logf("APIService v1beta1.metrics.k8s.io Available=%q", st)
			break
		}
		time.Sleep(time.Second)
	}
	disc, _ := runKubectl(kubectl, kc, "api-resources")
	t.Logf("kubectl api-resources with the broken APIService (tail):\n%s", tail(disc, 3))

	dir, errLog := collectClusterBundle(t, kc, outDir)
	return errLog, dir
}

// ---------------------------------------------------------------- simulator

type simProc struct {
	cmd  *exec.Cmd
	done chan error
	log  string
}

func startSim(t *testing.T, bin, bundle, home, logPath, kubectl string) *simProc {
	t.Helper()
	lf, err := os.Create(logPath)
	require.NoError(t, err)
	// free ports for everything: the kubeconfig names the apiserver's
	cmd := exec.Command(bin, "simulator", "--bundle-path", bundle, "--sim-home", home, "--reset",
		"--apiserver-port", "0", "--etcd-port", "0", "--etcd-peer-port", "0", "--kubelet-port", "0")
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	s := &simProc{cmd: cmd, done: make(chan error, 1), log: logPath}
	go func() { s.done <- cmd.Wait(); _ = lf.Close() }()
	t.Cleanup(func() { s.stop(t) })

	kc := filepath.Join(home, "admin.kubeconfig")
	deadline := time.Now().Add(10 * time.Minute)
	kubeOK := false
	for {
		select {
		case err := <-s.done:
			s.done <- err
			b, _ := os.ReadFile(logPath)
			t.Fatalf("simulator exited early (%v); log tail:\n%s", err, tail(string(b), 30))
		default:
		}
		if !kubeOK {
			if _, err := os.Stat(kc); err == nil {
				if _, err := runKubectl(kubectl, kc, "get", "ns"); err == nil {
					kubeOK = true
					t.Logf("simulator %s: kubeconfig works", filepath.Base(home))
				}
			}
		}
		b, _ := os.ReadFile(logPath)
		if kubeOK && bytes.Contains(b, []byte("All resources loaded successfully")) {
			t.Logf("simulator %s: bundle loaded", filepath.Base(home))
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("simulator did not finish loading; log tail:\n%s", tail(string(b), 30))
		}
		time.Sleep(2 * time.Second)
	}
}

func (s *simProc) stop(t *testing.T) {
	if s.cmd.Process == nil {
		return
	}
	select {
	case err := <-s.done:
		s.done <- err
		return // already gone
	default:
	}
	pgid := s.cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case err := <-s.done:
		s.done <- err
	case <-time.After(20 * time.Second):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		err := <-s.done
		s.done <- err
	}
}

func runKubectl(kubectl, kc string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, kubectl, append([]string{"--kubeconfig", kc}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String() + errb.String(), err
	}
	return out.String(), nil
}

func getJSON(t *testing.T, k func(...string) (string, error), args ...string) map[string]interface{} {
	t.Helper()
	out, err := k(append(args, "-o", "json")...)
	require.NoError(t, err, out)
	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	var obj map[string]interface{}
	require.NoError(t, dec.Decode(&obj))
	return obj
}

func failedObjects(t *testing.T, kubectl, kc string) []interface{} {
	t.Helper()
	out, err := runKubectl(kubectl, kc, "get", "failedobjects.supportbundlekit.io", "failedobjects", "-o", "json")
	require.NoError(t, err, out)
	var obj map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(out), &obj))
	spec, _ := obj["spec"].([]interface{})
	return spec
}

// ---------------------------------------------------------------- file helpers

func plantedNeedles() []string {
	var n []string
	for _, s := range []string{fakeToken, fakeSecret, fakeHelm} {
		n = append(n, s, base64.StdEncoding.EncodeToString([]byte(s)))
	}
	return n
}

// grepTree reports "file: needle" for every needle found in any file below
// dir, including the entries of zip files.
func grepTree(t *testing.T, dir string, needles []string) []string {
	t.Helper()
	var hits []string
	check := func(name string, b []byte) {
		for _, n := range needles {
			if bytes.Contains(b, []byte(n)) {
				hits = append(hits, name+": "+n)
			}
		}
	}
	for _, f := range listFiles(t, dir) {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		check(f, b)
		if strings.HasSuffix(f, ".zip") {
			zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			require.NoError(t, err)
			for _, zf := range zr.File {
				rc, err := zf.Open()
				require.NoError(t, err)
				zb, _ := io.ReadAll(rc)
				_ = rc.Close()
				check(f+"!"+zf.Name, zb)
			}
		}
	}
	return hits
}

func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	require.NoError(t, filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			files = append(files, filepath.ToSlash(p))
		}
		return nil
	}))
	return files
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	require.NoError(t, filepath.Walk(from, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	}))
}

func assertFileContains(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if assert.NoError(t, err) {
		assert.Contains(t, string(b), want)
	}
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ---------------------------------------------------------------- source bundle

type obj = map[string]interface{}

const rtTS = "2026-12-01T10:00:00Z"

func meta(name, ns string) obj {
	m := obj{"name": name, "creationTimestamp": rtTS, "resourceVersion": "1", "uid": "00000000-0000-0000-0000-" + fmt.Sprintf("%012d", len(name))}
	if ns != "" {
		m["namespace"] = ns
	}
	return m
}

func writeList(t *testing.T, root, rel, apiVersion, kind string, items ...obj) {
	t.Helper()
	for _, it := range items {
		it["apiVersion"], it["kind"] = apiVersion, kind
	}
	b, err := json.MarshalIndent(obj{"apiVersion": "v1", "kind": "List", "items": items}, "", " ")
	require.NoError(t, err)
	p := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, b, 0o644)) // JSON is valid YAML
}

func writeRTFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

func crd(group, version, kind, plural, scope string) obj {
	return obj{
		"metadata": meta(plural+"."+group, ""),
		"spec": obj{
			"group": group,
			"names": obj{"kind": kind, "listKind": kind + "List", "plural": plural, "singular": strings.ToLower(kind)},
			"scope": scope,
			"versions": []interface{}{obj{
				"name": version, "served": true, "storage": true,
				"schema":       obj{"openAPIV3Schema": obj{"type": "object", "x-kubernetes-preserve-unknown-fields": true}},
				"subresources": obj{"status": obj{}},
			}},
		},
		"status": obj{"acceptedNames": obj{"kind": kind, "plural": plural}, "storedVersions": []interface{}{version}},
	}
}

func pod(name, ns, node string, containers []string, initContainers []string, restarts int) obj {
	var cs, ics, cst, icst []interface{}
	for _, c := range containers {
		cs = append(cs, obj{"name": c, "image": "rancher/" + c + ":v2.12.0"})
		cst = append(cst, obj{"name": c, "ready": true, "restartCount": restarts, "image": "rancher/" + c + ":v2.12.0", "imageID": "",
			"state":     obj{"running": obj{"startedAt": rtTS}},
			"lastState": obj{"terminated": obj{"exitCode": 1, "reason": "Error", "startedAt": rtTS, "finishedAt": rtTS}}})
	}
	for _, c := range initContainers {
		ics = append(ics, obj{"name": c, "image": "rancher/" + c + ":v1"})
		icst = append(icst, obj{"name": c, "ready": true, "restartCount": 0, "image": "rancher/" + c + ":v1", "imageID": "",
			"state": obj{"terminated": obj{"exitCode": 0, "reason": "Completed", "startedAt": rtTS, "finishedAt": rtTS}}})
	}
	spec := obj{"nodeName": node, "serviceAccountName": "default", "containers": cs}
	status := obj{"phase": "Running", "podIP": "10.42.0.10", "containerStatuses": cst}
	if len(ics) > 0 {
		spec["initContainers"] = ics
		status["initContainerStatuses"] = icst
	}
	return obj{"metadata": meta(name, ns), "spec": spec, "status": status}
}

func coreEvent(name, ns, podName, reason, typ string) obj {
	return obj{
		"metadata":           meta(name, ns),
		"involvedObject":     obj{"kind": "Pod", "name": podName, "namespace": ns, "apiVersion": "v1"},
		"reason":             reason,
		"message":            reason + " for " + podName,
		"type":               typ,
		"firstTimestamp":     rtTS,
		"lastTimestamp":      rtTS,
		"count":              3,
		"source":             obj{"component": "kubelet", "host": "node1"},
		"reportingComponent": "",
		"reportingInstance":  "",
		"eventTime":          "null", // the manager writes null as "null"
	}
}

// coreEventRealNull is a core Event with a real JSON/YAML null eventTime, as
// written by older kits or by hand; it used to abort the whole load.
func coreEventRealNull(name, ns, podName, reason, typ string) obj {
	e := coreEvent(name, ns, podName, reason, typ)
	e["eventTime"] = nil
	e["count"] = 5
	return e
}

func writeSourceBundle(t *testing.T, root string) {
	t.Helper()
	nsList := append([]string{"default"}, rtNamespaces...)
	var nss []obj
	for _, n := range nsList {
		nss = append(nss, obj{"metadata": meta(n, ""), "spec": obj{"finalizers": []interface{}{"kubernetes"}}, "status": obj{"phase": "Active"}})
	}
	writeList(t, root, "yamls/cluster/v1/namespaces.yaml", "v1", "Namespace", nss...)

	node := func(name, ip string) obj {
		m := meta(name, "")
		m["labels"] = obj{"kubernetes.io/hostname": name, "node-role.kubernetes.io/control-plane": "true", "node-role.kubernetes.io/master": ""}
		return obj{"metadata": m,
			"spec": obj{"taints": []interface{}{obj{"key": "node-role.kubernetes.io/etcd", "value": "true", "effect": "NoExecute"}}},
			"status": obj{
				"addresses":       []interface{}{obj{"type": "InternalIP", "address": ip}, obj{"type": "Hostname", "address": name}},
				"daemonEndpoints": obj{"kubeletEndpoint": obj{"Port": 10250}},
				"nodeInfo":        obj{"kubeletVersion": "v1.33.5+rke2r1", "osImage": "SUSE Linux Enterprise Server 15 SP6", "containerRuntimeVersion": "containerd://2.0.5", "architecture": "amd64", "operatingSystem": "linux", "kernelVersion": "6.4.0", "kubeProxyVersion": "", "machineID": "x", "systemUUID": "x", "bootID": "x"},
				"conditions":      []interface{}{obj{"type": "Ready", "status": "True", "lastHeartbeatTime": rtTS, "lastTransitionTime": rtTS, "reason": "KubeletReady", "message": "kubelet is posting ready status"}},
			}}
	}
	writeList(t, root, "yamls/cluster/v1/nodes.yaml", "v1", "Node", node("node1", "10.0.0.5"), node("node2", "10.0.0.6"))

	writeList(t, root, "yamls/cluster/apiextensions.k8s.io/v1/customresourcedefinitions.yaml", "apiextensions.k8s.io/v1", "CustomResourceDefinition",
		crd("management.cattle.io", "v3", "Cluster", "clusters", "Cluster"),
		crd("management.cattle.io", "v3", "Setting", "settings", "Cluster"),
		crd("management.cattle.io", "v3", "Token", "tokens", "Cluster"),
		crd("provisioning.cattle.io", "v1", "Cluster", "clusters", "Namespaced"),
		crd("fleet.cattle.io", "v1alpha1", "Bundle", "bundles", "Namespaced"),
		crd("cluster.x-k8s.io", "v1beta1", "Machine", "machines", "Namespaced"),
		crd("helm.cattle.io", "v1", "HelmChartConfig", "helmchartconfigs", "Namespaced"),
	)

	writeList(t, root, "yamls/cluster/management.cattle.io/v3/clusters.yaml", "management.cattle.io/v3", "Cluster",
		obj{"metadata": meta("local", ""), "spec": obj{"displayName": "local", "internal": true}, "status": obj{"conditions": []interface{}{obj{"type": "Ready", "status": "True"}}}},
		obj{"metadata": meta("c-m-abc12345", ""), "spec": obj{"displayName": "abc", "fleetWorkspaceName": "fleet-default"}, "status": obj{"conditions": []interface{}{obj{"type": "Ready", "status": "False", "message": "waiting for cluster agent"}}}},
	)
	writeList(t, root, "yamls/cluster/management.cattle.io/v3/settings.yaml", "management.cattle.io/v3", "Setting",
		obj{"metadata": meta("server-url", ""), "value": "https://rancher.example.test", "default": ""},
		obj{"metadata": meta("first-login", ""), "value": "false", "default": "true"},
	)
	writeList(t, root, "yamls/cluster/management.cattle.io/v3/tokens.yaml", "management.cattle.io/v3", "Token",
		obj{"metadata": meta("token-abcde", ""), "token": fakeToken, "userId": "user-xyz", "authProvider": "local"},
	)
	writeList(t, root, "yamls/cluster/rbac.authorization.k8s.io/v1/clusterroles.yaml", "rbac.authorization.k8s.io/v1", "ClusterRole",
		obj{"metadata": meta("rt-reader", ""), "rules": []interface{}{obj{"apiGroups": []interface{}{""}, "resources": []interface{}{"pods", "pods/log"}, "verbs": []interface{}{"get", "list"}}}},
	)

	// namespaced
	writeList(t, root, "yamls/namespaced/default/v1/services.yaml", "v1", "Service",
		obj{"metadata": meta("kubernetes", "default"), "spec": obj{"clusterIP": "10.43.0.1", "clusterIPs": []interface{}{"10.43.0.1"}, "ports": []interface{}{obj{"name": "https", "port": 443, "protocol": "TCP", "targetPort": 6443}}, "type": "ClusterIP"}},
	)
	for _, ns := range rtNamespaces {
		writeList(t, root, "yamls/namespaced/"+ns+"/v1/serviceaccounts.yaml", "v1", "ServiceAccount", obj{"metadata": meta("default", ns)})
	}

	cmMeta := meta("rancher-config", "cattle-system")
	cmMeta["annotations"] = obj{"kubectl.kubernetes.io/last-applied-configuration": `{"apiVersion":"v1","kind":"ConfigMap","data":{"password":"` + fakeToken + `"}}`}
	writeList(t, root, "yamls/namespaced/cattle-system/v1/configmaps.yaml", "v1", "ConfigMap",
		obj{"metadata": cmMeta, "data": obj{"empty": "", "args": `--foo="bar"`, "priorityClassName": "rancher-critical"}},
	)
	writeList(t, root, "yamls/namespaced/cattle-system/v1/secrets.yaml", "v1", "Secret",
		obj{"metadata": meta("tls-rancher-internal", "cattle-system"), "type": "Opaque", "data": obj{"tls.key": base64.StdEncoding.EncodeToString([]byte(fakeSecret))}},
	)
	writeList(t, root, "yamls/namespaced/cattle-system/v1/pods.yaml", "v1", "Pod",
		pod("rancher-abc", "cattle-system", "node1", []string{"rancher"}, []string{"copy-config"}, 2),
	)
	writeList(t, root, "yamls/namespaced/cattle-system/v1/events.yaml", "v1", "Event",
		coreEvent("rancher-abc.backoff", "cattle-system", "rancher-abc", "BackOff", "Warning"),
		coreEvent("rancher-abc.pulled", "cattle-system", "rancher-abc", "Pulled", "Normal"),
		coreEventRealNull("rancher-abc.nulltime", "cattle-system", "rancher-abc", "Killing", "Normal"),
	)
	writeList(t, root, "yamls/namespaced/cattle-fleet-system/v1/pods.yaml", "v1", "Pod",
		pod("fleet-controller-xyz", "cattle-fleet-system", "node1", []string{"fleet-controller"}, nil, 0),
	)
	writeList(t, root, "yamls/namespaced/cattle-provisioning-capi-system/v1/pods.yaml", "v1", "Pod",
		pod("capi-controller-manager-xyz", "cattle-provisioning-capi-system", "node2", []string{"manager"}, nil, 0),
	)
	writeList(t, root, "yamls/namespaced/kube-system/helm.cattle.io/v1/helmchartconfigs.yaml", "helm.cattle.io/v1", "HelmChartConfig",
		obj{"metadata": meta("rke2-ingress-nginx", "kube-system"), "spec": obj{"valuesContent": "controller:\n  config:\n    password: " + fakeHelm + "\n"}},
	)
	writeList(t, root, "yamls/namespaced/fleet-default/provisioning.cattle.io/v1/clusters.yaml", "provisioning.cattle.io/v1", "Cluster",
		obj{"metadata": meta("abc", "fleet-default"),
			"spec":   obj{"kubernetesVersion": "v1.33.5+rke2r1", "bigNumber": bigInt, "rkeConfig": obj{"machinePools": []interface{}{obj{"name": "pool1", "quantity": 3}}}},
			"status": obj{"clusterName": "c-m-abc12345", "ready": false, "conditions": []interface{}{obj{"type": "Provisioned", "status": "False", "message": "waiting for machines"}}}},
	)
	writeList(t, root, "yamls/namespaced/fleet-default/cluster.x-k8s.io/v1beta1/machines.yaml", "cluster.x-k8s.io/v1beta1", "Machine",
		obj{"metadata": meta("abc-pool1-xyz", "fleet-default"),
			"spec":   obj{"clusterName": "abc", "bootstrap": obj{"dataSecretName": "abc-pool1-xyz-machine-bootstrap"}},
			"status": obj{"phase": "Provisioning"}},
	)
	writeList(t, root, "yamls/namespaced/fleet-local/fleet.cattle.io/v1alpha1/bundles.yaml", "fleet.cattle.io/v1alpha1", "Bundle",
		obj{"metadata": meta("fleet-agent-local", "fleet-local"),
			"spec": obj{"resources": []interface{}{obj{"name": "secret.yaml",
				"content": "apiVersion: v1\nkind: Secret\nmetadata:\n  name: agent-creds\ndata:\n  value: " + fakeSecret + "\n"}}}},
	)

	// pod logs, as the manager writes them
	writeRTFile(t, root, "logs/cattle-system/rancher-abc/rancher.log", "2026-12-01T10:00:01Z current rancher log line\n")
	writeRTFile(t, root, "logs/cattle-system/rancher-abc/rancher.log.1", "2026-12-01T09:00:01Z previous rancher log line\n")
	writeRTFile(t, root, "logs/cattle-system/rancher-abc/copy-config.log", "2026-12-01T08:59:00Z init container log line\n")
	writeRTFile(t, root, "logs/cattle-fleet-system/fleet-controller-xyz/fleet-controller.log", "fleet controller log line\n")
	writeRTFile(t, root, "logs/cattle-provisioning-capi-system/capi-controller-manager-xyz/manager.log", "capi log line\n")

	// node zips, laid out as hack/support-bundle-collector.sh zips the
	// directory hack/collector-rke2 fills: "<node>/logs/...", "<node>/configs/..."
	writeNodeZip(t, filepath.Join(root, "nodes", "node1.zip"), "node1", map[string]string{
		"logs/kernel.log":         "kernel current boot\n",
		"logs/kernel-1.log":       "kernel previous boot\n",
		"logs/networkmanager.log": "networkmanager line\n",
		"logs/rke2-server.log":    "rke2-server line\n",
		"configs/etc/hostname":    "node1\n",
	})
}

func writeNodeZip(t *testing.T, path, node string, files map[string]string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	zw := zip.NewWriter(f)
	dirs := map[string]bool{}
	for name := range files {
		// zip -r emits directory entries too
		parts := strings.Split(node+"/"+name, "/")
		for i := 1; i < len(parts); i++ {
			d := strings.Join(parts[:i], "/") + "/"
			if !dirs[d] {
				dirs[d] = true
				_, err := zw.Create(d)
				require.NoError(t, err)
			}
		}
	}
	for name, content := range files {
		w, err := zw.Create(node + "/" + name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, f.Close())
}
