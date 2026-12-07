package manager

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A supportconfig run that fails or exceeds its time limit leaves nothing in
// the host's /var/log: no archive, no .md5 and no work directory.
func TestCollectorRKE2SupportconfigFailureLeavesNoHostFiles(t *testing.T) {
	cases := map[string]struct {
		stub    string
		timeout string
	}{
		"fails after writing": {stub: `#!/bin/bash
while [ $# -gt 0 ]; do [ "$1" = "-B" ] && name=$2; shift; done
mkdir -p "$FAKE_HOST/var/log/scc_${name}/sub"
echo partial > "$FAKE_HOST/var/log/scc_${name}.txz"
echo md5 > "$FAKE_HOST/var/log/scc_${name}.txz.md5"
exit 1
`, timeout: "60"},
		"times out": {stub: `#!/bin/bash
while [ $# -gt 0 ]; do [ "$1" = "-B" ] && name=$2; shift; done
mkdir -p "$FAKE_HOST/var/log/scc_${name}"
echo partial > "$FAKE_HOST/var/log/scc_${name}/basic-environment.txt"
sleep 30
echo archive > "$FAKE_HOST/var/log/scc_${name}.txz"
`, timeout: "1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			host := makeFakeHost(t)
			writeFile(t, filepath.Join(host, "sbin", "supportconfig"), "#!/bin/bash\n", 0755)
			stubs := stubBin(t)
			writeFile(t, filepath.Join(stubs, "supportconfig"), c.stub, 0755)
			bundle := filepath.Join(t.TempDir(), "bundle")
			start := time.Now()
			runScript(t, append(baseEnv(t, stubs, false), "FAKE_HOST="+host, "SUPPORT_BUNDLE_NODE_SUPPORTCONFIG=true",
				"SUPPORT_BUNDLE_NODE_NAME=node-a", "SBK_SCC_TIMEOUT="+c.timeout), filepath.Join(repoRoot(t), "hack", "collector-rke2"), host, bundle)
			assert.Less(t, time.Since(start), 25*time.Second)
			left, err := filepath.Glob(filepath.Join(host, "var", "log", "scc_*"))
			require.NoError(t, err)
			assert.Empty(t, left, "no supportconfig artefacts may stay on the host")
			scc, _ := filepath.Glob(filepath.Join(bundle, "scc", "*"))
			assert.Empty(t, scc, "a failed run ships no archive")
			_ = os.RemoveAll(bundle)
		})
	}
}
