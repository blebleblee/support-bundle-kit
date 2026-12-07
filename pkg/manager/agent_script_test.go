package manager

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	require.NoError(t, err)
	return root
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte(content), mode))
}

// stubBin creates a directory with stub commands and returns it.
func stubBin(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "stubs")
	// chroot HOST CMD...: run CMD without changing root.
	writeFile(t, filepath.Join(dir, "chroot"), "#!/bin/bash\nshift\nexec \"$@\"\n", 0755)
	// journalctl: only rke2-server has entries; kernel logs exist for every boot.
	writeFile(t, filepath.Join(dir, "journalctl"), `#!/bin/bash
args="$*"
case "$args" in
  *"-u rke2-server"*) echo "rke2-server journal line" ;;
  *"-k"*) echo "kernel line for: $args" ;;
esac
exit 0
`, 0755)
	writeFile(t, filepath.Join(dir, "ps"), `#!/bin/bash
echo "root 1 /usr/bin/rke2 server --token=K10supersecret --datastore-endpoint=postgres://u:dbpass@db/x"
echo "root 2 /usr/bin/app --password hunter2 --log-level=debug"
echo "root 3 env AWS_SECRET_ACCESS_KEY=awssecret /bin/thing"
`, 0755)
	return dir
}

// fakeManager records node bundle uploads.
type fakeManager struct {
	mu      sync.Mutex
	uploads map[string][]byte
	status  int
}

func newFakeManager(status int) (*fakeManager, *httptest.Server) {
	fm := &fakeManager{uploads: map[string][]byte{}, status: status}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/nodes/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		fm.mu.Lock()
		fm.uploads[strings.TrimPrefix(r.URL.Path, "/nodes/")] = b
		fm.mu.Unlock()
		w.WriteHeader(fm.status)
	}))
	return fm, srv
}

// stubCollectors installs collector stubs that record their invocation.
func stubCollectors(t *testing.T, stubs, marker string, names ...string) {
	t.Helper()
	for _, n := range names {
		writeFile(t, filepath.Join(stubs, n), "#!/bin/bash\necho "+n+" >> \""+marker+"\"\nmkdir -p \"$2/logs\"\necho ran > \"$2/logs/"+n+".log\"\n", 0755)
	}
}

// runAgent runs the agent entry point once (no idling). It selects the
// collector by the OS ID, as by default; extraEnv may add
// SUPPORT_BUNDLE_NODE_COLLECTORS=auto.
func runAgent(t *testing.T, host, managerURL, collector string, stubs string, extraEnv ...string) (cache string, out string) {
	t.Helper()
	cache = filepath.Join(t.TempDir(), "cache")
	runner := filepath.Join(repoRoot(t), "hack", "support-bundle-collector.sh")
	env := append(baseEnv(t, stubs, false),
		"SUPPORT_BUNDLE_HOST_PATH="+host,
		"SUPPORT_BUNDLE_CACHE_PATH="+cache,
		"SUPPORT_BUNDLE_MANAGER_URL="+managerURL,
		"SUPPORT_BUNDLE_NODE_NAME=node-a",
		"SUPPORT_BUNDLE_COLLECTOR="+collector,
		"SUPPORT_BUNDLE_AGENT_NO_IDLE=1",
		"SUPPORT_BUNDLE_UPLOAD_RETRIES=1",
		"SUPPORT_BUNDLE_UPLOAD_RETRY_DELAY=1",
	)
	env = append(env, extraEnv...)
	return cache, runScript(t, env, runner)
}

func invocations(t *testing.T, marker string) []string {
	t.Helper()
	b, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return strings.Fields(string(b))
}

// Without --node-collectors the agent runs one collector, chosen as it always
// was: SUPPORT_BUNDLE_COLLECTOR, else collector-<os-id> with the SUSE IDs
// mapped to collector-sle-micro-rancher.
func TestAgentCollectorSelectionDefault(t *testing.T) {
	cases := []struct {
		name      string
		osID      string
		harvester bool
		collector string
		want      []string
		env       []string
	}{
		{"longhorn runs only collector-longhorn", "ubuntu", false, "longhorn", []string{"collector-longhorn"}, nil},
		{"longhorn on sles", "sles", false, "longhorn", []string{"collector-longhorn"}, nil},
		{"named harvester collector", "ubuntu", false, "harvester", []string{"collector-harvester"}, nil},
		{"sles uses the harvester wrapper", "sles", false, "", []string{"collector-sle-micro-rancher"}, nil},
		{"sl-micro uses the harvester wrapper", "sl-micro", false, "", []string{"collector-sle-micro-rancher"}, nil},
		{"harvester node", "sle-micro-rancher", true, "", []string{"collector-sle-micro-rancher"}, nil},
		{"dedicated os collector", "k3os", false, "", []string{"collector-k3os"}, nil},
		{"no collector for the os", "ubuntu", false, "", nil, nil},
		{"no longhorn auto-run", "ubuntu", false, "", nil, []string{"LONGHORN_LOG_PATH=/var/log/longhorn"}},
		{"the collection mode alone changes nothing", "sle-micro-rancher", true, "", []string{"collector-sle-micro-rancher"}, []string{"SUPPORT_BUNDLE_COLLECTOR_MODE=light"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := filepath.Join(t.TempDir(), "host")
			writeFile(t, filepath.Join(host, "etc", "os-release"), "ID="+tc.osID+"\n", 0644)
			if tc.harvester {
				writeFile(t, filepath.Join(host, "etc", "harvester-release.yaml"), "harvester: v1.5.0\n", 0644)
			}
			writeFile(t, filepath.Join(host, "var", "log", "longhorn", "x.log"), "lh\n", 0644)
			stubs := stubBin(t)
			marker := filepath.Join(t.TempDir(), "ran")
			stubCollectors(t, stubs, marker, "collector-rke2", "collector-harvester", "collector-sle-micro-rancher", "collector-k3os", "collector-longhorn")
			fm, srv := newFakeManager(http.StatusCreated)
			defer srv.Close()

			runAgent(t, host, srv.URL, tc.collector, stubs, tc.env...)
			assert.Equal(t, tc.want, invocations(t, marker))
			fm.mu.Lock()
			defer fm.mu.Unlock()
			assert.Contains(t, fm.uploads, "node-a")
			assert.False(t, zipHas(t, fm.uploads["node-a"], "node-a/configs/etc/harvester-release.yaml"))
		})
	}
}

func TestAgentUploadsAndCleansUp(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	marker := filepath.Join(t.TempDir(), "ran")
	stubCollectors(t, stubs, marker, "collector-ubuntu")
	fm, srv := newFakeManager(http.StatusCreated)
	defer srv.Close()

	cache, _ := runAgent(t, host, srv.URL, "", stubs)

	fm.mu.Lock()
	body := fm.uploads["node-a"]
	fm.mu.Unlock()
	require.NotEmpty(t, body)
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	require.NoError(t, err)
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	assert.Contains(t, names, "node-a/logs/collector-ubuntu.log")

	entries, err := os.ReadDir(cache)
	require.NoError(t, err)
	assert.Empty(t, entries, "zip and staging dir are removed after a successful upload")
}

func TestAgentUploadFailureDoesNotCrash(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	marker := filepath.Join(t.TempDir(), "ran")
	stubCollectors(t, stubs, marker, "collector-ubuntu")
	_, srv := newFakeManager(http.StatusInternalServerError)
	defer srv.Close()

	// runScript requires exit 0: a failed upload must not fail the agent
	// (errexit would make the DaemonSet restart it and redo the collection).
	cache, out := runAgent(t, host, srv.URL, "", stubs)
	assert.Contains(t, out, "Failed to upload")
	assert.FileExists(t, filepath.Join(cache, "node_bundle.zip"), "bundle kept for inspection")
	assert.Equal(t, []string{"collector-ubuntu"}, invocations(t, marker), "collection ran once")
}

func TestAgentUnreachableManagerDoesNotCrash(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	marker := filepath.Join(t.TempDir(), "ran")
	stubCollectors(t, stubs, marker, "collector-ubuntu")

	_, out := runAgent(t, host, "http://127.0.0.1:1", "", stubs)
	assert.Contains(t, out, "Failed to upload")
}

func TestAgentEmptyNodeNameKeepsBundle(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	marker := filepath.Join(t.TempDir(), "ran")
	stubCollectors(t, stubs, marker, "collector-ubuntu")
	fm, srv := newFakeManager(http.StatusCreated)
	defer srv.Close()

	// no SUPPORT_BUNDLE_NODE_NAME and no /etc/hostname
	runAgent(t, host, srv.URL, "", stubs, "SUPPORT_BUNDLE_NODE_NAME=")
	fm.mu.Lock()
	defer fm.mu.Unlock()
	assert.NotEmpty(t, fm.uploads["unknown-node"], "bundle uploaded under a fallback node name")
}

// nodeScripts are the scripts the agent image ships: the entry point and
// the collectors.
func nodeScripts(t *testing.T) []string {
	t.Helper()
	collectors, err := filepath.Glob(filepath.Join(repoRoot(t), "hack", "collector-*"))
	require.NoError(t, err)
	require.NotEmpty(t, collectors)
	return append([]string{filepath.Join(repoRoot(t), "hack", "support-bundle-collector.sh")}, collectors...)
}

func TestEntryPointIsExecutable(t *testing.T) {
	info, err := os.Stat(filepath.Join(repoRoot(t), "hack", "support-bundle-collector.sh"))
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&0111)
}

func TestScriptsSyntax(t *testing.T) {
	scripts := nodeScripts(t)
	if libs, _ := filepath.Glob(filepath.Join(repoRoot(t), "hack", "*.sh")); len(libs) > 0 {
		scripts = append(scripts, libs...)
	}
	for _, s := range scripts {
		head, err := os.ReadFile(s)
		require.NoError(t, err)
		if !strings.HasPrefix(string(head), "#!/bin/bash") && !strings.HasSuffix(s, ".sh") {
			continue // not a bash script
		}
		out, err := exec.Command("bash", "-n", s).CombinedOutput()
		assert.NoError(t, err, "%s: %s", filepath.Base(s), out)
	}
}

func zipHas(t *testing.T, body []byte, name string) bool {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	require.NoError(t, err)
	for _, f := range zr.File {
		if f.Name == name {
			return true
		}
	}
	return false
}

func TestCollectorsNeverSeeTheAccessToken(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	seen := filepath.Join(t.TempDir(), "seen")
	writeFile(t, filepath.Join(stubs, "collector-ubuntu"), "#!/bin/bash\necho \"token=[${SUPPORT_BUNDLE_ACCESS_TOKEN:-}]\" > \""+seen+"\"\n", 0755)
	_, srv := newFakeManager(http.StatusCreated)
	defer srv.Close()
	runAgent(t, host, srv.URL, "", stubs, "SUPPORT_BUNDLE_ACCESS_TOKEN=tok-123")
	b, err := os.ReadFile(seen)
	require.NoError(t, err)
	assert.Equal(t, "token=[]\n", string(b))
}

// startAgent runs the agent script in the background, without the test-only
// no-idle exit, as it runs in a pod.
func startAgent(t *testing.T, host, managerURL, collector, stubs string) *exec.Cmd {
	t.Helper()
	env := append(baseEnv(t, stubs, false),
		"SUPPORT_BUNDLE_HOST_PATH="+host,
		"SUPPORT_BUNDLE_CACHE_PATH="+filepath.Join(t.TempDir(), "cache"),
		"SUPPORT_BUNDLE_MANAGER_URL="+managerURL,
		"SUPPORT_BUNDLE_NODE_NAME=node-a",
		"SUPPORT_BUNDLE_COLLECTOR="+collector,
		"SUPPORT_BUNDLE_UPLOAD_RETRIES=1",
		"SUPPORT_BUNDLE_UPLOAD_RETRY_DELAY=1",
	)
	cmd := exec.Command(filepath.Join(repoRoot(t), "hack", "support-bundle-collector.sh"))
	cmd.Env = env
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

// waitExit waits for the agent to exit and returns its exit code, failing
// after the deadline (the kubelet would SIGKILL it after its grace period).
func waitExit(t *testing.T, cmd *exec.Cmd, deadline time.Duration) int {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		require.NoError(t, err)
		return 0
	case <-time.After(deadline):
		t.Fatalf("agent did not exit within %s of SIGTERM", deadline)
		return -1
	}
}

// When the manager deletes the DaemonSet, an idle agent must stop at once and
// cleanly: without a TERM trap, bash as PID 1 ignores SIGTERM, the kubelet
// SIGKILLs it and every agent pod ends as "Error".
func TestAgentStopsCleanlyOnSIGTERMWhenIdle(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	stubCollectors(t, stubs, filepath.Join(t.TempDir(), "ran"), "collector-ubuntu")
	fm, srv := newFakeManager(http.StatusCreated)
	defer srv.Close()

	cmd := startAgent(t, host, srv.URL, "", stubs)
	require.Eventually(t, func() bool {
		fm.mu.Lock()
		defer fm.mu.Unlock()
		return len(fm.uploads["node-a"]) > 0
	}, 20*time.Second, 50*time.Millisecond, "the agent uploads before idling")
	time.Sleep(200 * time.Millisecond)

	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	assert.Equal(t, 0, waitExit(t, cmd, 5*time.Second))
}

// SIGTERM during a long collector (e.g. supportconfig) stops the collector
// and the agent at once, instead of after the collector finishes.
func TestAgentStopsCollectorOnSIGTERM(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	stubCollectors(t, stubs, filepath.Join(t.TempDir(), "ran"), "collector-ubuntu")
	started := filepath.Join(t.TempDir(), "slow-started")
	stopped := filepath.Join(t.TempDir(), "slow-stopped")
	writeFile(t, filepath.Join(stubs, "collector-slow"), "#!/bin/bash\ntrap 'touch \""+stopped+"\"; exit 143' TERM\ntouch \""+started+"\"\nsleep 600 &\nwait $!\n", 0755)
	_, srv := newFakeManager(http.StatusCreated)
	defer srv.Close()

	cmd := startAgent(t, host, srv.URL, "slow", stubs)
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, 20*time.Second, 50*time.Millisecond)

	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	assert.Equal(t, 0, waitExit(t, cmd, 5*time.Second))
	_, err := os.Stat(stopped)
	assert.NoError(t, err, "the running collector got SIGTERM too")
}

func TestAgentUploadsWithAccessToken(t *testing.T) {
	m, srv := newTestServer(t, "agent-token", "node-a")
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\n", 0644)
	stubs := stubBin(t)
	stubCollectors(t, stubs, filepath.Join(t.TempDir(), "ran"), "collector-ubuntu")

	// without the token the manager rejects the upload
	_, out := runAgent(t, host, srv.URL, "", stubs)
	assert.Contains(t, out, "Failed to upload")
	assert.Contains(t, pendingNodes(m), "node-a")

	_, out = runAgent(t, host, srv.URL, "", stubs, "SUPPORT_BUNDLE_ACCESS_TOKEN=agent-token")
	assert.Contains(t, out, "Node bundle uploaded")
	assert.NotContains(t, pendingNodes(m), "node-a")
	assert.NotContains(t, out, "agent-token", "the token is not echoed")
}

// baseEnv builds an environment whose PATH has the stubs first. With withYq
// false, PATH has only the system dirs, and a system dir that has yq (GitHub's
// Ubuntu runners ship it in /usr/bin) is replaced by a copy without it, so yq
// is unavailable. Redaction is on (the manager's --redact); tests of the
// default turn it off with SUPPORT_BUNDLE_REDACT=false later in the list (the
// last value wins).
func baseEnv(t *testing.T, stubs string, withYq bool) []string {
	t.Helper()
	path := stubs
	for _, dir := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		path += ":" + withoutYq(t, dir)
	}
	if withYq {
		path = stubs + ":" + os.Getenv("PATH")
	}
	return []string{"PATH=" + path, "HOME=" + t.TempDir(), "JOURNALCTL=journalctl", "SUPPORT_BUNDLE_REDACT=true"}
}

// withoutYq returns dir, or, when dir has a yq, a temporary dir of symlinks to
// everything in dir except yq.
func withoutYq(t *testing.T, dir string) string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "yq")); err != nil {
		return dir
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	mirror := t.TempDir()
	for _, e := range entries {
		if e.Name() == "yq" {
			continue
		}
		require.NoError(t, os.Symlink(filepath.Join(dir, e.Name()), filepath.Join(mirror, e.Name())))
	}
	return mirror
}

func makeFakeHost(t *testing.T) string {
	t.Helper()
	host := filepath.Join(t.TempDir(), "host")
	writeFile(t, filepath.Join(host, "etc", "hostname"), "node-a", 0644)
	writeFile(t, filepath.Join(host, "etc", "os-release"), "ID=ubuntu\nVERSION_ID=\"22.04\"\n", 0644)
	writeFile(t, filepath.Join(host, "etc", "rancher", "rke2", "config.yaml"), secretRKE2Config, 0600)
	writeFile(t, filepath.Join(host, "etc", "rancher", "rke2", "config.yaml.d", "50-extra.yaml"), "token: K10supersecret\n", 0600)
	writeFile(t, filepath.Join(host, "etc", "rancher", "rke2", "registries.yaml"),
		"configs:\n  reg.example.com:\n    auth:\n      username: bob\n      password: regpass\n      auth: cm9iOnJlZ3Bhc3M=\n", 0600)
	writeFile(t, filepath.Join(host, "etc", "rancher", "rke2", "rke2.yaml"), "users:\n- user:\n    client-key-data: kubeconfigsecret\n", 0600)
	writeFile(t, filepath.Join(host, "etc", "rancher", "rke2", "cloud.conf"), "[Global]\nuser = admin\npassword = vcpass\n", 0600)
	writeFile(t, filepath.Join(host, "etc", "rancher", "agent", "rancher2_connection_info.json"), `{"kubeConfig":"token: connsecret"}`, 0600)
	writeFile(t, filepath.Join(host, "etc", "rancher", "agent", "config.yaml"), "workDirectory: /var/lib/rancher/agent/work\n", 0644)
	writeFile(t, filepath.Join(host, "etc", "rancher", "node", "password"), "nodepw", 0600)
	writeFile(t, filepath.Join(host, "etc", "rancher", "k3s", "config.yaml"), "token: k3ssecret\n", 0600)
	writeFile(t, filepath.Join(host, "var", "lib", "rancher", "rke2", "agent", "logs", "kubelet.log"),
		strings.Repeat("old kubelet line\n", 200)+"newest kubelet line\n", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "syslog"), "sample syslog content\n", 0644)
	return host
}

func runScript(t *testing.T, env []string, script string, args ...string) string {
	t.Helper()
	// Execute directly (not "bash script") so the shebang flags apply: the
	// collectors run with -u in production and must not trip over unset vars.
	cmd := exec.Command(script, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "script %s failed:\n%s", filepath.Base(script), out)
	return string(out)
}

const secretRKE2Config = `token: K10supersecret::server:abc
agent-token: agentsecret
server: https://10.0.0.1:9345
etcd-s3-access-key: AKIAEXAMPLE
etcd-s3-secret-key: s3secretvalue
datastore-endpoint: postgres://user:dbpass@db:5432/k3s
kube-apiserver-arg:
  - "oidc-client-secret=oidcsecret"
  - "audit-log-maxage=30"
service-account-key-file: /var/lib/rancher/sa.key
`
