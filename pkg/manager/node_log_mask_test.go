package manager

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSbkMaskLogMasksJournalLines(t *testing.T) {
	pw := "Pw" + "9x" + "Hunter"
	aws := "wJal" + strings.Repeat("rXUt", 9)
	in := strings.Join([]string{
		"Dec 01 10:00:00 n1 rke2[1]: time=x level=info msg=\"starting\" password=" + pw,
		"Dec 01 10:00:01 n1 sh[2]: export AWS_SECRET_ACCESS_KEY=" + aws,
		`Dec 01 10:00:02 n1 app[3]: {"user":"a","token":"` + pw + `"}`,
		"Dec 01 10:00:03 n1 curl[4]: Authorization: Basic " + pw + "xx",
		"Dec 01 10:00:04 n1 git[5]: fetching https://u:" + pw + "@git.example.com/r",
		"Dec 01 10:00:05 n1 kubelet[6]: --token-auth-file=/etc/tokens.csv --registry-password=" + pw,
		"Dec 01 10:00:06 n1 app[7]: password: ${DB_PASSWORD} token expired, refreshing",
		"Dec 01 10:00:07 n1 app[8]: secretName: tls-ingress tokenTTL=3600",
	}, "\n") + "\n"
	got := maskWith(t, "sbk_mask_log", "messages.log", in)
	for _, s := range []string{pw, aws} {
		assert.NotContains(t, got, s)
	}
	for _, keep := range []string{"--token-auth-file=/etc/tokens.csv", "password: ${DB_PASSWORD} token expired, refreshing",
		"secretName: tls-ingress tokenTTL=3600", "git.example.com/r", `"user":"a"`} {
		assert.Contains(t, got, keep)
	}
}

func TestSbkMaskLogsRemovesCompressedRotations(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "messages.log"), []byte("password=Pw9xHunter\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "messages-1.xz"), []byte("x"), 0644))
	cmd := exec.Command("/bin/bash", "-c", `export SUPPORT_BUNDLE_REDACT=true; source "$1"; sbk_mask_logs "$2"`, "bash",
		filepath.Join(repoRoot(t), "hack", "sbk-redact-lib.sh"), dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	b, err := os.ReadFile(filepath.Join(dir, "messages.log"))
	require.NoError(t, err)
	assert.Equal(t, "password=***\n", string(b))
	_, err = os.Stat(filepath.Join(dir, "messages-1.xz"))
	assert.True(t, os.IsNotExist(err))
}
