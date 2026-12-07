package manager

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Script tests run the real hack/ scripts against a fake host tree. chroot,
// journalctl and ps are replaced by stubs on PATH so no root is needed and
// output is deterministic.

func hostTreeDigest(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	var paths []string
	require.NoError(t, filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		paths = append(paths, p)
		return nil
	}))
	sort.Strings(paths)
	for _, p := range paths {
		info, err := os.Lstat(p)
		require.NoError(t, err)
		_, _ = fmt.Fprintf(h, "%s %d %v\n", p, info.Size(), info.Mode())
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			require.NoError(t, err)
			h.Write(b)
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

var allSecrets = []string{"K10supersecret", "agentsecret", "AKIAEXAMPLE", "s3secretvalue", "dbpass",
	"oidcsecret", "regpass", "cm9i", "connsecret", "kubeconfigsecret", "nodepw", "vcpass", "k3ssecret",
	"hunter2", "awssecret"}

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			require.NoError(t, err)
			rel, _ := filepath.Rel(root, p)
			files[rel] = string(b)
		}
		return nil
	}))
	return files
}

func assertNoSecrets(t *testing.T, files map[string]string) {
	t.Helper()
	for name, content := range files {
		for _, s := range allSecrets {
			assert.NotContains(t, content, s, "secret %q leaked in %s", s, name)
		}
	}
}

var validLogName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?\.log$`)

func testCollectorRKE2(t *testing.T, withYq bool) {
	host := makeFakeHost(t)
	bundle := filepath.Join(t.TempDir(), "bundle")
	before := hostTreeDigest(t, host)

	env := append(baseEnv(t, stubBin(t), withYq), "SBK_LOG_CAP_BYTES=1024")
	runScript(t, env, filepath.Join(repoRoot(t), "hack", "collector-rke2"), host, bundle)

	assert.Equal(t, before, hostTreeDigest(t, host), "collector must not modify the host")

	files := readTree(t, bundle)
	assertNoSecrets(t, files)

	yamls := []string{
		filepath.Join("rke2", "config.yaml"),
		filepath.Join("rke2", "config.yaml.d", "50-extra.yaml"),
		filepath.Join("k3s", "config.yaml"),
		filepath.Join("agent", "config.yaml"),
	}
	if withYq {
		cfg := files[filepath.Join("configs", "etc", "rancher", "rke2", "config.yaml")]
		assert.Contains(t, cfg, "server: https://10.0.0.1:9345", "non-secret settings are kept")
		assert.Contains(t, cfg, "/var/lib/rancher/sa.key", "file paths are kept")
		assert.Contains(t, cfg, "audit-log-maxage=30")
		for _, y := range yamls {
			assert.Contains(t, files, filepath.Join("configs", "etc", "rancher", y))
		}
	} else {
		// fail closed: YAML that cannot be parsed and masked is not shipped
		for _, y := range yamls {
			assert.NotContains(t, files, filepath.Join("configs", "etc", "rancher", y))
		}
		assert.Contains(t, files[filepath.Join("configs", "etc", "rancher", "rke2", "skipped-files.txt")], "config.yaml (could not be masked)")
		// non-YAML configs are still masked line by line
		assert.Contains(t, files[filepath.Join("configs", "etc", "rancher", "rke2", "cloud.conf")], "password = ***")
	}

	for _, skipped := range []string{
		filepath.Join("configs", "etc", "rancher", "rke2", "rke2.yaml"),
		filepath.Join("configs", "etc", "rancher", "agent", "rancher2_connection_info.json"),
		filepath.Join("configs", "etc", "rancher", "node", "password"),
	} {
		assert.NotContains(t, files, skipped)
	}
	assert.Contains(t, files[filepath.Join("configs", "etc", "rancher", "agent", "skipped-files.txt")], "rancher2_connection_info.json")

	// Logs: valid container names, no empty files, kubelet capped to newest bytes
	logsDir := filepath.Join(bundle, "logs")
	entries, err := os.ReadDir(logsDir)
	require.NoError(t, err)
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
		assert.Regexp(t, validLogName, e.Name(), "log file names become simulator container names")
		info, err := e.Info()
		require.NoError(t, err)
		assert.NotZero(t, info.Size(), "%s should not be empty", e.Name())
	}
	for _, want := range []string{"kernel.log", "kernel-1.log", "kernel-2.log", "rke2-server.log", "kubelet.log", "syslog.log", "processes.log"} {
		assert.True(t, names[want], "missing %s, have %v", want, names)
	}
	assert.False(t, names["networkmanager.log"], "empty unit logs are removed")

	kubelet := files[filepath.Join("logs", "kubelet.log")]
	assert.LessOrEqual(t, len(kubelet), 1024)
	assert.Contains(t, kubelet, "newest kubelet line")

	procs := files[filepath.Join("logs", "processes.log")]
	assert.Contains(t, procs, "--token=***")
	assert.Contains(t, procs, "--log-level=debug")
}

func TestCollectorRKE2RedactsAndKeepsHostUntouched(t *testing.T) {
	requireYq(t)
	testCollectorRKE2(t, true)
}

func TestCollectorRKE2FailsClosedWithoutYq(t *testing.T) {
	testCollectorRKE2(t, false)
}

func TestCollectorRKE2SupportconfigIsOptIn(t *testing.T) {
	host := makeFakeHost(t)
	// A fake supportconfig that writes its archive into the host /var/log like the real one.
	writeFile(t, filepath.Join(host, "sbin", "supportconfig"), "#!/bin/bash\n", 0755)
	stubs := stubBin(t)
	writeFile(t, filepath.Join(stubs, "supportconfig"), `#!/bin/bash
while [ $# -gt 0 ]; do [ "$1" = "-B" ] && name=$2; shift; done
mkdir -p "$FAKE_HOST/var/log"
echo archive > "$FAKE_HOST/var/log/scc_${name}.txz"
echo md5 > "$FAKE_HOST/var/log/scc_${name}.txz.md5"
`, 0755)
	script := filepath.Join(repoRoot(t), "hack", "collector-rke2")

	bundle := filepath.Join(t.TempDir(), "bundle")
	runScript(t, append(baseEnv(t, stubs, false), "FAKE_HOST="+host), script, host, bundle)
	_, err := os.Stat(filepath.Join(bundle, "scc"))
	assert.True(t, os.IsNotExist(err), "supportconfig must not run by default")

	bundle = filepath.Join(t.TempDir(), "bundle")
	runScript(t, append(baseEnv(t, stubs, false), "FAKE_HOST="+host, "SUPPORT_BUNDLE_NODE_SUPPORTCONFIG=true",
		"SUPPORT_BUNDLE_NODE_NAME=node-a"), script, host, bundle)
	scc, err := filepath.Glob(filepath.Join(bundle, "scc", "scc_*.txz"))
	require.NoError(t, err)
	assert.Len(t, scc, 1, "supportconfig archive is moved into the bundle")
	left, err := filepath.Glob(filepath.Join(host, "var", "log", "scc_*"))
	require.NoError(t, err)
	assert.Empty(t, left, "no supportconfig artefacts may stay on the host")
}

func TestCollectorLonghornNeverCopiesVolumeData(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	bundle := filepath.Join(t.TempDir(), "bundle")
	writeFile(t, filepath.Join(host, "var", "lib", "longhorn", "replicas", "pvc-1", "volume-head-000.img"), "VOLUMEDATA", 0644)
	writeFile(t, filepath.Join(host, "etc", "hostname"), "node-a", 0644)
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)

	cmd := exec.Command(filepath.Join(repoRoot(t), "hack", "collector-longhorn"), host, bundle)
	cmd.Env = append(baseEnv(t, stubBin(t), false), "LONGHORN_LOG_PATH=", "SUPPORT_BUNDLE_NODE_COLLECTORS=auto")
	out, _ := cmd.CombinedOutput() // the script tolerates missing files with non-zero steps
	t.Logf("%s", out)

	for name, content := range readTree(t, bundle) {
		assert.NotContains(t, content, "VOLUMEDATA", "volume data copied into %s", name)
		assert.NotContains(t, name, ".img")
	}
}

func TestCollectorLonghornCopiesOnlyCappedLogs(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	bundle := filepath.Join(t.TempDir(), "bundle")
	writeFile(t, filepath.Join(host, "var", "log", "longhorn", "longhorn-engine.log"), strings.Repeat("x", 4096)+"tail-marker\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "longhorn", "core.dump"), "not a log", 0644)
	writeFile(t, filepath.Join(host, "etc", "hostname"), "node-a", 0644)
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)

	cmd := exec.Command(filepath.Join(repoRoot(t), "hack", "collector-longhorn"), host, bundle)
	cmd.Env = append(baseEnv(t, stubBin(t), false), "LONGHORN_LOG_PATH=", "LOG_CAP_BYTES=100", "SUPPORT_BUNDLE_NODE_COLLECTORS=auto")
	out, _ := cmd.CombinedOutput()
	t.Logf("%s", out)

	files := readTree(t, bundle)
	engine := files[filepath.Join("logs", "longhorn-engine.log")]
	assert.Contains(t, engine, "tail-marker")
	assert.LessOrEqual(t, len(engine), 100)
	assert.NotContains(t, files, filepath.Join("logs", "core.dump"))
}

// With --node-collectors=auto the agent picks collectors by what the node
// runs.
func TestAgentCollectorSelectionAuto(t *testing.T) {
	cases := []struct {
		name      string
		osID      string
		harvester bool
		collector string
		want      []string
		env       []string
		longhorn  bool
	}{
		{"ubuntu with harvester requested skips harvester", "ubuntu", false, "harvester", []string{"collector-rke2"}, nil, false},
		{"sles uses the generic collector, not the harvester wrapper", "sles", false, "harvester", []string{"collector-rke2"}, nil, false},
		{"sl-micro without harvester", "sl-micro", false, "", []string{"collector-rke2"}, nil, false},
		{"harvester node runs harvester once", "sle-micro-rancher", true, "harvester", []string{"collector-harvester"}, []string{"SUPPORT_BUNDLE_COLLECTOR_MODE=harvester"}, false},
		{"harvester node in light mode by default", "sle-micro-rancher", true, "", []string{"collector-rke2"}, nil, false},
		{"dedicated os collector", "k3os", false, "", []string{"collector-k3os"}, nil, false},
		{"extra longhorn collector", "ubuntu", false, "longhorn", []string{"collector-rke2", "collector-longhorn"}, nil, false},
		{"duplicates are run once", "ubuntu", false, "rke2,collector-rke2", []string{"collector-rke2"}, nil, false},
		// collector mode (SUPPORT_BUNDLE_COLLECTOR_MODE from the manager)
		{"harvester mode keeps the full collection", "sle-micro-rancher", true, "", []string{"collector-harvester"}, []string{"SUPPORT_BUNDLE_COLLECTOR_MODE=harvester"}, false},
		{"light mode on a harvester node", "sle-micro-rancher", true, "", []string{"collector-rke2"}, []string{"SUPPORT_BUNDLE_COLLECTOR_MODE=light"}, false},
		{"light mode ignores the harvester extra collector", "sle-micro-rancher", true, "harvester", []string{"collector-rke2"}, []string{"SUPPORT_BUNDLE_COLLECTOR_MODE=light"}, false},
		{"light mode with supportconfig requested", "sle-micro-rancher", true, "", []string{"collector-harvester"}, []string{"SUPPORT_BUNDLE_COLLECTOR_MODE=light", "SUPPORT_BUNDLE_NODE_SUPPORTCONFIG=true"}, false},
		// longhorn auto-run
		{"longhorn logs on a plain node", "ubuntu", false, "", []string{"collector-rke2", "collector-longhorn"}, nil, true},
		{"no longhorn auto-run on harvester", "sle-micro-rancher", true, "", []string{"collector-harvester"}, []string{"SUPPORT_BUNDLE_COLLECTOR_MODE=harvester"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := filepath.Join(t.TempDir(), "host")
			writeFile(t, filepath.Join(host, "etc", "os-release"), "ID="+tc.osID+"\n", 0644)
			if tc.harvester {
				writeFile(t, filepath.Join(host, "etc", "harvester-release.yaml"), "harvester: v1.5.0\n", 0644)
			}
			if tc.longhorn {
				writeFile(t, filepath.Join(host, "var", "log", "longhorn", "x.log"), "lh\n", 0644)
			}
			stubs := stubBin(t)
			marker := filepath.Join(t.TempDir(), "ran")
			stubCollectors(t, stubs, marker, "collector-rke2", "collector-harvester", "collector-sle-micro-rancher", "collector-k3os", "collector-longhorn")
			fm, srv := newFakeManager(http.StatusCreated)
			defer srv.Close()

			runAgent(t, host, srv.URL, tc.collector, stubs, append([]string{"SUPPORT_BUNDLE_NODE_COLLECTORS=auto"}, tc.env...)...)
			assert.Equal(t, tc.want, invocations(t, marker))
			fm.mu.Lock()
			defer fm.mu.Unlock()
			assert.Contains(t, fm.uploads, "node-a")
			if tc.harvester && tc.want[0] == "collector-rke2" {
				assert.True(t, zipHas(t, fm.uploads["node-a"], "node-a/configs/etc/harvester-release.yaml"), "light mode keeps the Harvester release info")
			}
		})
	}
}

func TestCollectorLonghornMasksAndBounds(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	bundle := filepath.Join(t.TempDir(), "bundle")
	writeFile(t, filepath.Join(host, "etc", "hostname"), "node-a", 0644)
	writeFile(t, filepath.Join(host, "etc", "multipath.conf"), "defaults {\n  user_friendly_names yes\n}\nchap_password = hunter2\n", 0644)
	writeFile(t, filepath.Join(host, "var", "lib", "rancher", "rke2", "agent", "logs", "kubelet.log"), "rke2 kubelet\n", 0644)
	for i, name := range []string{"messages", "messages-1", "messages-2", "messages-3", "messages-4"} {
		p := filepath.Join(host, "var", "log", name)
		writeFile(t, p, name+"\n", 0644)
		ts := time.Now().Add(-time.Duration(i) * time.Hour)
		require.NoError(t, os.Chtimes(p, ts, ts))
	}
	// collector-rke2 already wrote kubelet.log
	writeFile(t, filepath.Join(bundle, "logs", "kubelet.log"), "from rke2 collector\n", 0644)

	cmd := exec.Command(filepath.Join(repoRoot(t), "hack", "collector-longhorn"), host, bundle)
	cmd.Env = append(baseEnv(t, stubBin(t), false), "LONGHORN_LOG_PATH=", "SUPPORT_BUNDLE_NODE_COLLECTORS=auto")
	out, _ := cmd.CombinedOutput()
	t.Logf("%s", out)

	files := readTree(t, bundle)
	assert.Equal(t, "from rke2 collector\n", files[filepath.Join("logs", "kubelet.log")], "another collector's file is not overwritten")
	assert.Equal(t, "rke2 kubelet\n", files[filepath.Join("logs", "kubelet-longhorn.log")])
	var rotations []string
	for name := range files {
		if strings.HasPrefix(name, filepath.Join("logs", "messages")) {
			rotations = append(rotations, name)
		}
	}
	assert.Len(t, rotations, 3, "only the newest rotations are kept: %v", rotations)
	assert.NotContains(t, files, filepath.Join("logs", "messages-4"))
	procs := files[filepath.Join("hostinfos", "processes_info")]
	assert.Contains(t, procs, "--token=***")
	assert.NotContains(t, procs, "hunter2")
	mp := files[filepath.Join("hostinfos", "multipath.conf")]
	assert.Contains(t, mp, "user_friendly_names yes")
	assert.NotContains(t, mp, "hunter2")
}

func TestMaskProcessesExtraForms(t *testing.T) {
	f := filepath.Join(t.TempDir(), "ps")
	writeFile(t, f, strings.Join([]string{
		"root 1 curl -u admin:s3cret https://x",
		"root 2 curl -H Authorization: Bearer eyJabc.def",
		"root 3 curl -H Authorization: Basic YWRtaW46cGFzcw==",
		"root 4 mysql -uroot -pdbsecret db",
		"root 5 tar -pcf /tmp/x.tar /etc",
		"",
	}, "\n"), 0644)
	lib := filepath.Join(repoRoot(t), "hack", "sbk-redact-lib.sh")
	cmd := exec.Command("bash", "-c", "export SUPPORT_BUNDLE_REDACT=true; source \"$0\" && sbk_mask_processes \"$1\"", lib, f)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	b, err := os.ReadFile(f)
	require.NoError(t, err)
	got := string(b)
	for _, secret := range []string{"s3cret", "eyJabc", "YWRtaW46cGFzcw", "dbsecret"} {
		assert.NotContains(t, got, secret)
	}
	assert.Contains(t, got, "tar -pcf /tmp/x.tar", "-p of other tools is not a password")
	assert.Contains(t, got, "-u ***:***")
}

func TestCollectorRKE2WithoutJournal(t *testing.T) {
	// Alpine/OpenRC k3s node: no journalctl, services log to /var/log
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "hostname"), "node-a", 0644)
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=alpine\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "k3s.log"), "k3s openrc log line\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "containerd-runtime.log"), "containerd file line\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "kubelet-1.log"), "kubelet file line\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "messages"), "alpine messages line\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "syslog"), "syslog line\n", 0644)
	writeFile(t, filepath.Join(host, "var", "lib", "rancher", "k3s", "agent", "containerd", "containerd.log"), "k3s containerd line\n", 0644)

	stubs := filepath.Join(t.TempDir(), "stubs")
	writeFile(t, filepath.Join(stubs, "chroot"), "#!/bin/bash\nshift\nexec \"$@\"\n", 0755)
	writeFile(t, filepath.Join(stubs, "dmesg"), "#!/bin/bash\necho 'kernel ring buffer line'\n", 0755)
	writeFile(t, filepath.Join(stubs, "ps"), "#!/bin/bash\necho 'root 1 /sbin/init'\n", 0755)
	// no journal: JOURNALCTL names a command that does not exist (a build
	// image may have journalctl in /usr/bin)
	env := []string{"PATH=" + stubs + ":/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + t.TempDir(), "JOURNALCTL=sbk-test-no-journalctl"}
	bundle := filepath.Join(t.TempDir(), "bundle")
	runScript(t, env, filepath.Join(repoRoot(t), "hack", "collector-rke2"), host, bundle)

	files := readTree(t, bundle)
	want := map[string]string{
		"k3s.log":                 "k3s openrc log line",
		"containerd.log":          "containerd file line",
		"kubelet.log":             "kubelet file line",
		"messages.log":            "alpine messages line",
		"syslog.log":              "syslog line",
		"k3s-containerd-file.log": "k3s containerd line",
		"kernel.log":              "kernel ring buffer line",
	}
	for name, content := range want {
		assert.Contains(t, files[filepath.Join("logs", name)], content, "missing fallback for %s", name)
	}
	for name := range files {
		if strings.HasPrefix(name, "logs"+string(filepath.Separator)) {
			assert.Regexp(t, validLogName, filepath.Base(name))
		}
	}
}

// Node log and process list forms that hold credentials.
func TestSbkMaskLogLeakForms(t *testing.T) {
	pw := "Pw" + "7q" + "Zebra"
	key := "MIIE" + strings.Repeat("pQIBAAKCAQEA", 4)
	tok := "x7" + strings.Repeat("kq9z", 10)
	sig := "a1B2" + strings.Repeat("c3D4", 6)
	ts := "Dec 05 10:00:00 n1 app[1]: "
	cases := []struct{ line, secret string }{
		{ts + `{"privateKey":"-----BEGIN RSA PRIVATE KEY-----\n` + key + `\n-----END RSA PRIVATE KEY-----"}`, key},
		{ts + `key: -----BEGIN PRIVATE KEY----- ` + key + ` -----END PRIVATE KEY-----`, key},
		{ts + `tls.key=-----BEGIN EC PRIVATE KEY-----\n` + key, key},
		{ts + `{"password":"correct ` + pw + ` battery"}`, pw},
		{ts + `password: "p@ss,` + pw + `;1"`, pw},
		{ts + `password: '` + pw + `'`, pw},
		{ts + `PASSWORD='a ` + pw + `'`, pw},
		{ts + `{\"password\":\"a ` + pw + `\"}`, pw},
		{ts + `kubectl create secret generic x --from-literal=password=` + pw, pw},
		{ts + `docker run --env=NPM_TOKEN=` + pw, pw},
		{ts + `helm install --set=auth.password=` + pw, pw},
		{ts + `JAVA_OPTS=-Dspring.datasource.password=` + pw, pw},
		{ts + `opts: password=` + pw, pw},
		{ts + `rke2 etcd-snapshot s3 --etcd-s3-secret-key ` + pw, pw},
		{ts + `connecting to redis://:` + pw + `@redis:6379`, pw},
		{ts + `curl -u admin:` + pw + ` https://x`, pw},
		{ts + `mysql -uroot -p` + pw + ` db`, pw},
		{ts + `sshpass -p ` + pw + ` ssh root@h`, pw},
		{ts + `{"auths":{"r":{"auth":"` + tok + `"}}}`, tok},
		{ts + `echo root:` + pw + ` | chpasswd`, pw},
		{ts + `sshKeyContents: ` + tok, tok},
		{ts + `"customData":"` + tok + `"`, tok},
		{ts + `GET https://r.example.com/v3/import/` + tok + `_c-m-abc12.yaml`, tok},
		{ts + `url=https://r.example.com/elemental/registration/` + tok, tok},
		{ts + `GET https://a.blob.core.windows.net/c?sv=1&sig=` + sig + `&se=2`, sig},
		{ts + `GET https://b.s3.amazonaws.com/k?X-Amz-Credential=` + sig + `&X-Amz-Signature=` + sig, sig},
	}
	var in []string
	for _, c := range cases {
		in = append(in, c.line)
	}
	pemBlock := []string{ts + "loaded key:", "    -----BEGIN RSA PRIVATE KEY-----", "    " + key, "    " + tok, "    -----END RSA PRIVATE KEY-----", ts + "next"}
	got := maskWith(t, "sbk_mask_log", "messages.log", strings.Join(append(in, pemBlock...), "\n")+"\n")
	lines := strings.Split(got, "\n")
	for i, c := range cases {
		assert.NotContains(t, lines[i], c.secret, "line %d: %s", i, lines[i])
	}
	assert.NotContains(t, got, key)
	assert.NotContains(t, got, tok)
	for _, keep := range []string{"-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----", ts + "next",
		"--from-literal=password=***", "/v3/import/***_c-m-abc12.yaml", "curl -u admin:***", "&se=2"} {
		assert.Contains(t, got, keep)
	}
	// unrelated forms are kept
	benign := "Dec 05 n1 sh[2]: tar -pcf /tmp/x.tar /etc; journalctl -u rke2-server; image@sha256:" + strings.Repeat("ab", 32) + "\n" +
		"Dec 05 n1 sh[2]: docker run -u 1000:1000 img; uid 0f8fad5b-d9cb-469f-a165-70867728950e 10.0.0.1:6443\n" +
		"Dec 05 n1 rke2[3]: failed to refresh token: Unauthorized; invalid password: too short\n" +
		"Dec 05 n1 rke2[3]: error getting credentials: exit status 1; x509: basic constraints; Basic authentication\n" +
		"Dec 05 n1 rke2[3]: secret: cattle-system/tls-rancher\n"
	assert.Equal(t, benign, maskWith(t, "sbk_mask_log", "b.log", benign))
}

func TestMaskProcessesLeakForms(t *testing.T) {
	pw := "Pw" + "7q" + "Zebra"
	f := filepath.Join(t.TempDir(), "ps")
	writeFile(t, f, strings.Join([]string{
		"root 1 sshpass -p " + pw + " ssh root@h",
		"root 2 redis-cli -u redis://:" + pw + "@r:6379",
		"root 3 rke2 etcd-snapshot save --etcd-s3-secret-key " + pw,
		"root 4 java -Dspring.datasource.password=" + pw + " -jar app.jar",
		"root 5 kubectl create secret generic x --from-literal=password=" + pw,
		"",
	}, "\n"), 0644)
	lib := filepath.Join(repoRoot(t), "hack", "sbk-redact-lib.sh")
	out, err := exec.Command("bash", "-c", "export SUPPORT_BUNDLE_REDACT=true; source \"$0\" && sbk_mask_processes \"$1\"", lib, f).CombinedOutput()
	require.NoError(t, err, string(out))
	b, err := os.ReadFile(f)
	require.NoError(t, err)
	assert.NotContains(t, string(b), pw, string(b))
}

// High-confidence credential shapes are masked in node logs and ps output.
func TestNodeMasksHighConfidenceShapes(t *testing.T) {
	rancherTok := "token-" + "zq9xk" + ":" + strings.Repeat("m4", 27)
	kcTok := "kubeconfig-" + "u-ab1cd2efg" + ":" + strings.Repeat("h7", 27)
	jwt := "eyJ" + strings.Repeat("hbGc", 4) + ".eyJ" + strings.Repeat("zdWI", 4) + "." + strings.Repeat("Sg_9", 6)
	aws := "AK" + "IA" + "Z7XV2MNB4TPQ3EGR"
	key := "MIIE" + strings.Repeat("pQIBAAKCAQEA", 4)
	in := strings.Join([]string{
		"Dec 05 n1 sh[1]: rancher login " + rancherTok + " --skip-verify",
		"Dec 05 n1 sh[1]: using " + kcTok,
		"Dec 05 n1 sh[1]: projected " + jwt + " mounted",
		"Dec 05 n1 sh[1]: key id " + aws + " in use",
		"Dec 05 n1 sh[1]: key -----BEGIN PRIVATE KEY-----\\n" + key + "\\n-----END PRIVATE KEY-----",
	}, "\n") + "\n"
	for _, fn := range []string{"sbk_mask_log", "sbk_mask_processes"} {
		got := maskWith(t, fn, "x.log", in)
		for _, s := range []string{rancherTok[6:], kcTok[len(kcTok)-54:], jwt, aws, key} {
			assert.NotContains(t, got, s, fn)
		}
		assert.Contains(t, got, "token-zq9xk:***", fn)
	}
}

// Shell masks: timestamped and syslog-prefixed key bodies are
// masked; durations and docker port mappings are kept.
func TestSbkMaskLogPrefixedPEMAndDurations(t *testing.T) {
	key := "MIIE" + strings.Repeat("pQIBAAKCAQEA", 4)
	key2 := "AAAA" + strings.Repeat("B3NzaC1yc2", 4)
	var in []string
	for _, p := range []string{"2026-12-05T10:00:00.123456789Z ", "Dec  5 10:00:00 node-a app[12]: ", "    "} {
		in = append(in, p+"-----BEGIN RSA PRIVATE KEY-----", p+key, p+key2, p+"-----END RSA PRIVATE KEY-----", p+"done")
	}
	benign := []string{
		"Dec 05 n1 kubelet[1]: --authentication-token-webhook-cache-ttl=2m0s --token-ttl=24h0m0s",
		"Dec 05 n1 sh[2]: docker run -p3306:3306 mysql:8",
	}
	got := maskWith(t, "sbk_mask_log", "m.log", strings.Join(append(in, benign...), "\n")+"\n")
	assert.NotContains(t, got, key)
	assert.NotContains(t, got, key2)
	assert.Contains(t, got, "2026-12-05T10:00:00.123456789Z ***\n")
	assert.Contains(t, got, "Dec  5 10:00:00 node-a app[12]: ***\n")
	for _, b := range benign {
		assert.Contains(t, got, b)
	}
	ps := maskWith(t, "sbk_mask_processes", "ps", "root 1 kube-apiserver --token-ttl=24h0m0s --oidc-client-secret=abc\n")
	assert.Equal(t, "root 1 kube-apiserver --token-ttl=24h0m0s --oidc-client-secret=***\n", ps)
}

// CRI (pod log files) and klog prefixes before key bodies.
func TestSbkMaskLogCRIAndKlogPEM(t *testing.T) {
	key := "MIIE" + strings.Repeat("pQIBAAKCAQEA", 4)
	var in []string
	prefixes := []string{
		"2026-12-05T10:00:00.123456789Z stdout F ",
		"2026-12-05T10:00:00.1+01:00 stderr P ",
		"Dec  5 10:00:00 node-a k3s[12]: I1205 10:00:00.000000    1 x.go:1] ",
		"E1205 10:00:00.123456   42 pkg/y.go:123] ",
	}
	for _, p := range prefixes {
		in = append(in, p+"-----BEGIN PRIVATE KEY-----", p+key, p+"-----END PRIVATE KEY-----")
	}
	got := maskWith(t, "sbk_mask_log", "m.log", strings.Join(in, "\n")+"\n")
	assert.NotContains(t, got, key)
	for _, p := range prefixes {
		assert.Contains(t, got, p+"***\n", p)
	}
}

// By default collector-longhorn writes the same tree as it always did: the
// journal and the RKE2 file log as kubelet.log, every syslog rotation, the
// Longhorn log directory with its subdirectories, and nothing masked.
func TestCollectorLonghornDefaultLayout(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	bundle := filepath.Join(t.TempDir(), "bundle")
	writeFile(t, filepath.Join(host, "etc", "hostname"), "node-a", 0644)
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	writeFile(t, filepath.Join(host, "etc", "multipath.conf"), "chap_password = hunter2\n", 0644)
	writeFile(t, filepath.Join(host, "var", "lib", "rancher", "rke2", "agent", "logs", "kubelet.log"), "rke2 kubelet\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "longhorn", "longhorn-manager.log"), "manager\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "longhorn", "im", "instance-manager.log"), "im password=hunter2\n", 0644)
	for _, name := range []string{"messages", "messages-1", "messages-2", "messages-3", "messages-4", "syslog", "syslog.1.gz"} {
		writeFile(t, filepath.Join(host, "var", "log", name), name+"\n", 0644)
	}

	cmd := exec.Command(filepath.Join(repoRoot(t), "hack", "collector-longhorn"), host, bundle)
	cmd.Env = append(baseEnv(t, stubBin(t), false), "LONGHORN_LOG_PATH=/var/log/longhorn", "SUPPORT_BUNDLE_REDACT=false")
	out, _ := cmd.CombinedOutput()
	t.Logf("%s", out)

	files := readTree(t, bundle)
	logs := func(n string) string { return filepath.Join("logs", n) }
	assert.Equal(t, "rke2 kubelet\n", files[logs("kubelet.log")])
	assert.NotContains(t, files, logs("kubelet-journal.log"))
	assert.NotContains(t, files, logs("kubelet-longhorn.log"))
	for _, name := range []string{"messages", "messages-1", "messages-2", "messages-3", "messages-4", "syslog", "syslog.1.gz",
		"k3s-service.log", "k3s-agent-service.log", "dmesg.log"} {
		assert.Contains(t, files, logs(name))
	}
	assert.Equal(t, "manager\n", files[logs("longhorn-manager.log")])
	assert.Equal(t, "im password=hunter2\n", files[logs(filepath.Join("im", "instance-manager.log"))], "subdirectories kept, nothing masked")
	assert.Contains(t, files[filepath.Join("hostinfos", "multipath.conf")], "hunter2")
	assert.Contains(t, files[filepath.Join("hostinfos", "processes_info")], "--password hunter2")
	assert.Contains(t, files, filepath.Join("hostinfos", "hostinfo"))

	// --redact masks the same tree
	bundle = filepath.Join(t.TempDir(), "bundle")
	cmd = exec.Command(filepath.Join(repoRoot(t), "hack", "collector-longhorn"), host, bundle)
	cmd.Env = append(baseEnv(t, stubBin(t), false), "LONGHORN_LOG_PATH=/var/log/longhorn")
	out, _ = cmd.CombinedOutput()
	t.Logf("%s", out)
	files = readTree(t, bundle)
	assert.Equal(t, "im password=***\n", files[logs(filepath.Join("im", "instance-manager.log"))])
	assert.Contains(t, files, logs("messages-4"))
	assert.NotContains(t, files, logs("syslog.1.gz"), "compressed rotations cannot be masked")
	for name, content := range files {
		assert.NotContains(t, content, "hunter2", name)
	}
}

// The masks of sbk-redact-lib.sh only act with SUPPORT_BUNDLE_REDACT=true.
func TestSbkMasksAreOffWithoutRedact(t *testing.T) {
	lib := filepath.Join(repoRoot(t), "hack", "sbk-redact-lib.sh")
	for _, fn := range []string{"sbk_mask_text", "sbk_mask_yaml", "sbk_mask_processes", "sbk_mask_log"} {
		f := filepath.Join(t.TempDir(), "f")
		content := "password: hunter2\n"
		writeFile(t, f, content, 0644)
		out, err := exec.Command("bash", "-c", "unset SUPPORT_BUNDLE_REDACT; source \"$0\" && "+fn+" \"$1\"", lib, f).CombinedOutput()
		require.NoError(t, err, string(out))
		b, err := os.ReadFile(f)
		require.NoError(t, err, fn)
		assert.Equal(t, content, string(b), fn)
	}
}

// The tests run the collectors directly (the image also sets the bit).
func TestCollectorsAreExecutable(t *testing.T) {
	for _, s := range nodeScripts(t)[1:] {
		info, err := os.Stat(s)
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&0111, "%s must be executable", filepath.Base(s))
	}
}
