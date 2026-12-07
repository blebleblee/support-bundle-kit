package manager

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

// fakeKubectl answers the calls hack/collect-standalone.sh makes. It records
// its arguments, the applied manifest and the token secret in state.
const fakeKubectl = `#!/bin/bash
state=$FAKE_STATE
echo "$*" >> "$state/calls"
case "$*" in
  version*) exit 0 ;;
  *"get nodes"*"conditions[*]"*) [ -n "${FAKE_NODES:-}" ] && printf '%b' "$FAKE_NODES" ;;
  "auth can-i"*) echo yes ;;
  "get namespace "*) exit 1 ;;
  "get namespaces"*) printf 'default kube-system cattle-system c-m-abcd1234 unrelated ' ;;
  "create namespace"*|"label "*|*" label "*) exit 0 ;;
  api-resources*) printf '%s\n' pods secrets deployments.apps tokens.management.cattle.io clusters.management.cattle.io contents.fleet.cattle.io bundles.fleet.cattle.io virtualmachines.kubevirt.io ;;
  *"create secret generic"*)
    for a in "$@"; do case "$a" in --from-file=token=*) cp "${a#--from-file=token=}" "$state/token" ;; esac; done ;;
  *"apply -f"*)
    for a in "$@"; do [ -f "$a" ] && cp "$a" "$state/manifest.yaml"; done ;;
  *"get job"*|*"get pods"*) ;;
  *"get --raw /api/v1/namespaces/"*"/proxy/status?token="*)
    printf '{"BundleName":"x","Phase":"done","Error":false,"ErrorMessage":"","Progress":100,"FileName":"bundle-x.zip","FileSize":5,"SecretScanFindings":2}\n' ;;
  *port-forward*)
    echo $$ > "$state/pf.pid"
    if [ -n "$FAKE_PF_PORT" ]; then echo "Forwarding from 127.0.0.1:$FAKE_PF_PORT -> 8080"; exec sleep 300; fi
    exit 1 ;;
  "proxy "*)
    echo $$ > "$state/proxy.pid"
    echo "$*" > "$state/proxy.args"
    for a in "$@"; do case "$a" in --unix-socket=*) sock=${a#--unix-socket=} ;; esac; done
    if [ -n "$FAKE_SOCK" ] && [ -n "${sock:-}" ]; then
      ln -s "$FAKE_SOCK" "$sock"; echo "Starting to serve on $sock"; exec sleep 300
    fi
    exit 1 ;;
  *"get --raw /api/v1/namespaces/"*"/proxy/bundle?token="*) printf 'VIAPX' ;;
  *delete*) exit 0 ;;
  *) echo "fake kubectl: unexpected $*" >&2; exit 1 ;;
esac
`

// standaloneExtraEnv is added to the script's environment by runStandalone.
var standaloneExtraEnv []string

func runStandalone(t *testing.T, pfPort string, extra ...string) (state, out string, outDir string, err error) {
	t.Helper()
	state = t.TempDir()
	stubs := t.TempDir()
	writeFile(t, filepath.Join(stubs, "kubectl"), fakeKubectl, 0755)
	outDir = t.TempDir()
	args := append([]string{filepath.Join(repoRoot(t), "hack", "collect-standalone.sh"), "--output", outDir, "--timeout", "60"}, extra...)
	cmd := exec.Command("/bin/bash", args...)
	cmd.Env = append([]string{"PATH=" + stubs + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "FAKE_STATE=" + state, "FAKE_PF_PORT=" + pfPort}, standaloneExtraEnv...)
	b, err := cmd.CombinedOutput()
	return state, string(b), outDir, err
}

func TestCollectStandaloneEndToEnd(t *testing.T) {
	var gotToken, statusToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/proxy/status") {
			// through kubectl proxy, with the token as a header
			statusToken = r.Header.Get("X-Support-Bundle-Token")
			_, _ = w.Write([]byte(`{"BundleName":"x","Phase":"done","Error":false,"ErrorMessage":"","Progress":100,"FileName":"bundle-x.zip","FileSize":5,"SecretScanFindings":2}`))
			return
		}
		gotToken = r.Header.Get("X-Support-Bundle-Token")
		if r.URL.Path != "/bundle" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ZIPPY"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	// kubectl proxy serves on a unix socket: the fake links it to this one
	sockDir, err := os.MkdirTemp("/tmp", "sbk")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(sockDir) }()
	sock := filepath.Join(sockDir, "s")
	l, err := net.Listen("unix", sock)
	require.NoError(t, err)
	unixSrv := &http.Server{Handler: srv.Config.Handler}
	go func() { _ = unixSrv.Serve(l) }()
	defer func() { _ = unixSrv.Close() }()
	standaloneExtraEnv = []string{"FAKE_SOCK=" + sock}
	defer func() { standaloneExtraEnv = nil }()

	state, out, outDir, err := runStandalone(t, u.Port(), "--image", "registry.example/sbk:test")
	require.NoError(t, err, out)

	// No proxy or port-forward survives the script, and the proxy is
	// on a unix socket limited to the status path, not a TCP port
	for _, f := range []string{"proxy.pid", "pf.pid"} {
		b, rerr := os.ReadFile(filepath.Join(state, f))
		require.NoError(t, rerr, f)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		require.NotZero(t, pid)
		alive := func() bool { return syscall.Kill(pid, 0) == nil }
		for i := 0; i < 20 && alive(); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if alive() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("%s: process %d still runs after the script exited", f, pid)
		}
	}
	pargs, err := os.ReadFile(filepath.Join(state, "proxy.args"))
	require.NoError(t, err)
	assert.Contains(t, string(pargs), "--unix-socket=")
	assert.Contains(t, string(pargs), "--accept-paths=^/api/v1/namespaces/sbk-")
	assert.NotContains(t, string(pargs), "--port")

	b, err := os.ReadFile(filepath.Join(outDir, "bundle-x.zip"))
	require.NoError(t, err, out)
	assert.Equal(t, "ZIPPY", string(b))
	token, err := os.ReadFile(filepath.Join(state, "token"))
	require.NoError(t, err)
	assert.Len(t, string(token), 48)
	assert.Equal(t, string(token), gotToken, "the bundle is downloaded with the run's token")
	assert.Equal(t, string(token), statusToken, "status is polled with the run's token in a header")
	assert.Contains(t, out, "secret scan found 2")

	calls, err := os.ReadFile(filepath.Join(state, "calls"))
	require.NoError(t, err)
	assert.NotContains(t, string(calls), string(token), "the token never appears on a kubectl command line")
	assert.Contains(t, string(calls), "delete clusterrolebinding,clusterrole -l app.kubernetes.io/name=sbk-")
	assert.Contains(t, string(calls), "delete namespace sbk-", "the namespace it created is removed")

	manifest, err := os.ReadFile(filepath.Join(state, "manifest.yaml"))
	require.NoError(t, err)
	m := string(manifest)
	assert.NotContains(t, m, "sbk-standalone", "every object is renamed for the run")
	assert.NotContains(t, m, "kind: Namespace")
	assert.Contains(t, m, "image: registry.example/sbk:test")
	assert.NotContains(t, m, "rancher/support-bundle-kit:master-head")
	assert.Contains(t, m, "value: default,kube-system,cattle-system,c-m-abcd1234\n")
	assert.NotContains(t, m, "unrelated")

	docs := strings.Split(m, "\n---\n")
	var role map[string]interface{}
	for _, d := range docs {
		var obj map[string]interface{}
		require.NoError(t, yaml.Unmarshal([]byte(d), &obj), d)
		if obj["kind"] == "ClusterRole" {
			role = obj
		}
		if md, ok := obj["metadata"].(map[string]interface{}); ok && md["namespace"] != nil {
			assert.True(t, strings.HasPrefix(fmt.Sprint(md["namespace"]), "sbk-"))
		}
	}
	require.NotNil(t, role)
	rules := fmt.Sprint(role["rules"])
	assert.Contains(t, rules, "apiGroups:[apps] resources:[deployments]")
	assert.Contains(t, rules, "apiGroups:[fleet.cattle.io] resources:[bundles]")
	assert.Contains(t, rules, "apiGroups:[management.cattle.io] resources:[clusters]")
	assert.Contains(t, rules, "apiGroups:[kubevirt.io] resources:[virtualmachines]")
	assert.NotContains(t, rules, "tokens")
	assert.NotContains(t, rules, "contents")
	assert.NotContains(t, rules, "secrets")
	assert.NotContains(t, rules, "*", "discovery replaces the static wildcard rule")
}

func TestCollectStandaloneFallsBackToServiceProxy(t *testing.T) {
	_, out, outDir, err := runStandalone(t, "")
	require.NoError(t, err, out)
	b, err := os.ReadFile(filepath.Join(outDir, "bundle-x.zip"))
	require.NoError(t, err)
	assert.Equal(t, "VIAPX", string(b))
}

func TestCollectStandaloneStaticManifestIsValid(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "standalone", "standalone.yaml"))
	require.NoError(t, err)
	kinds := map[string]bool{}
	for _, d := range strings.Split(string(b), "\n---\n") {
		var obj map[string]interface{}
		require.NoError(t, yaml.Unmarshal([]byte(d), &obj))
		kinds[fmt.Sprint(obj["kind"])] = true
		if obj["kind"] == "ClusterRole" {
			rules := obj["rules"].([]interface{})
			core := rules[0].(map[string]interface{})
			assert.Equal(t, []interface{}{""}, core["apiGroups"])
			for _, r := range core["resources"].([]interface{}) {
				assert.NotContains(t, []string{"secrets", "nodes/proxy", "pods/exec", "pods/attach", "pods/portforward", "*"}, r)
			}
			for _, rule := range rules[1:] {
				assert.NotContains(t, rule.(map[string]interface{})["apiGroups"], "", "the wildcard rule must not include the core group")
				assert.NotContains(t, rule.(map[string]interface{})["apiGroups"], "*")
			}
		}
	}
	for _, k := range []string{"Namespace", "ServiceAccount", "ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding", "Service", "Job"} {
		assert.True(t, kinds[k], "missing %s", k)
	}
}

// The manager never goes to a dead or pressured node: tolerating everything
// (as before) also tolerated node.kubernetes.io/not-ready and unreachable, and
// on a cluster with a dead node the manager could land there and hang.
func TestCollectStandalonePlacesManagerOnHealthyNodesOnly(t *testing.T) {
	standaloneExtraEnv = []string{"FAKE_NODES=" +
		"good-cp\tlinux\tReady=True,DiskPressure=False,\tnode-role.kubernetes.io/control-plane dedicated.example/db \n" +
		"good-cp2\tlinux\tReady=True,\tnode-role.kubernetes.io/etcd dedicated.example/db \n" +
		"dead\tlinux\tReady=Unknown,\tnode.kubernetes.io/unreachable node.kubernetes.io/unreachable custom.example/dead-only \n" +
		"full\tlinux\tReady=True,DiskPressure=True,\tnode.kubernetes.io/disk-pressure \n" +
		"cordoned\tlinux\tReady=True,\tnode.kubernetes.io/unschedulable \n" +
		"win\twindows\tReady=True,\t\n"}
	defer func() { standaloneExtraEnv = nil }()
	state, out, _, err := runStandalone(t, "")
	require.NoError(t, err, out)
	assert.Contains(t, out, "dead (not Ready)")
	assert.Contains(t, out, "full (under resource pressure)")
	assert.Contains(t, out, "win (windows)")

	manifest, err := os.ReadFile(filepath.Join(state, "manifest.yaml"))
	require.NoError(t, err)
	var job map[string]interface{}
	for _, d := range strings.Split(string(manifest), "\n---\n") {
		var obj map[string]interface{}
		require.NoError(t, yaml.Unmarshal([]byte(d), &obj), d)
		if obj["kind"] == "Job" {
			job = obj
		}
	}
	require.NotNil(t, job)
	spec := job["spec"].(map[string]interface{})["template"].(map[string]interface{})["spec"].(map[string]interface{})
	// Decoded as the API server does: a malformed term (e.g. matchFields as a
	// map instead of a list) fails here; a duplicate YAML key fails above.
	jobYAML, err := yaml.Marshal(job)
	require.NoError(t, err)
	var typed batchv1.Job
	require.NoError(t, yaml.UnmarshalStrict(jobYAML, &typed))
	var names []string
	for _, term := range typed.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		require.Len(t, term.MatchFields, 1)
		assert.Equal(t, "metadata.name", term.MatchFields[0].Key)
		assert.Equal(t, corev1.NodeSelectorOpIn, term.MatchFields[0].Operator)
		names = append(names, term.MatchFields[0].Values...)
	}
	assert.ElementsMatch(t, []string{"good-cp", "good-cp2", "cordoned"}, names)
	seen := map[string]bool{}
	for _, tol := range typed.Spec.Template.Spec.Tolerations {
		assert.False(t, seen[tol.Key], "toleration %q listed twice", tol.Key)
		seen[tol.Key] = true
		assert.Equal(t, corev1.TolerationOpExists, tol.Operator)
	}
	var keys []string
	for _, tol := range spec["tolerations"].([]interface{}) {
		m := tol.(map[string]interface{})
		require.NotEmpty(t, m["key"], "no catch-all toleration")
		keys = append(keys, fmt.Sprint(m["key"]))
	}
	assert.Contains(t, keys, "dedicated.example/db", "a healthy node's own taint is tolerated")
	assert.Contains(t, keys, "node.kubernetes.io/unschedulable", "cordoned nodes stay usable")
	assert.NotContains(t, keys, "node.kubernetes.io/unreachable")
	assert.NotContains(t, keys, "node.kubernetes.io/disk-pressure")
	assert.NotContains(t, keys, "custom.example/dead-only", "taints of skipped nodes are not tolerated")
}

func TestCollectStandaloneStopsWhenNoNodeCanRunTheManager(t *testing.T) {
	standaloneExtraEnv = []string{"FAKE_NODES=dead\tlinux\tReady=Unknown,\t\n"}
	defer func() { standaloneExtraEnv = nil }()
	state, out, _, err := runStandalone(t, "")
	require.Error(t, err)
	assert.Contains(t, out, "no node can run the collector: dead (not Ready)")
	_, statErr := os.Stat(filepath.Join(state, "manifest.yaml"))
	assert.True(t, os.IsNotExist(statErr), "nothing is applied")
}
