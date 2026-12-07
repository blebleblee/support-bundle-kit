package manager

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A collector stopped (SIGTERM) while supportconfig runs leaves nothing
// in the host's /var/log, and stale artefacts of earlier killed runs are
// removed at the start.
func TestCollectorRKE2SupportconfigTermLeavesNoHostFiles(t *testing.T) {
	host := makeFakeHost(t)
	writeFile(t, filepath.Join(host, "sbin", "supportconfig"), "#!/bin/bash\n", 0755)
	stubs := stubBin(t)
	started := filepath.Join(t.TempDir(), "started")
	writeFile(t, filepath.Join(stubs, "supportconfig"), `#!/bin/bash
while [ $# -gt 0 ]; do [ "$1" = "-B" ] && name=$2; shift; done
mkdir -p "$FAKE_HOST/var/log/scc_${name}"
echo partial > "$FAKE_HOST/var/log/scc_${name}/basic-environment.txt"
touch "$FAKE_STARTED"
sleep 60
echo archive > "$FAKE_HOST/var/log/scc_${name}.txz"
`, 0755)

	// leftovers of earlier killed runs: removed; a user's own archive: kept
	stale := filepath.Join(host, "var", "log", "scc_supportconfig_node-a_4242")
	writeFile(t, filepath.Join(stale, "x.txt"), "old", 0644)
	writeFile(t, stale+".txz", "old", 0644)
	writeFile(t, filepath.Join(host, "var", "log", "scc_supportbundle_old.txz"), "old", 0644)
	own := filepath.Join(host, "var", "log", "scc_myhost_250101_1200.txz")
	writeFile(t, own, "mine", 0644)
	old := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{stale, stale + ".txz", filepath.Join(host, "var", "log", "scc_supportbundle_old.txz"), own} {
		require.NoError(t, os.Chtimes(p, old, old))
	}

	bundle := filepath.Join(t.TempDir(), "bundle")
	cmd := exec.Command(filepath.Join(repoRoot(t), "hack", "collector-rke2"), host, bundle)
	cmd.Env = append(baseEnv(t, stubs, false), "FAKE_HOST="+host, "FAKE_STARTED="+started,
		"SUPPORT_BUNDLE_NODE_SUPPORTCONFIG=true", "SUPPORT_BUNDLE_NODE_NAME=node-a", "SBK_SCC_TIMEOUT=120")
	require.NoError(t, cmd.Start())
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		require.True(t, time.Now().Before(deadline), "supportconfig did not start")
		time.Sleep(100 * time.Millisecond)
	}
	start := time.Now()
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the collector did not stop on SIGTERM")
	}
	assert.Less(t, time.Since(start), 15*time.Second)

	left, err := filepath.Glob(filepath.Join(host, "var", "log", "scc_*"))
	require.NoError(t, err)
	assert.Equal(t, []string{own}, left, "only the user's own supportconfig archive stays")
}
