package collectors

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func redactLib(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "..", "hack", "sbk-redact-lib.sh"))
	require.NoError(t, err)
	return p
}

// The node masks (SBK_SENSITIVE_KEY_RE and sbk_mask_text) agree with the
// shared corpus of key_sync_test.go.
func TestNodeMasksAgreeOnCredentialKeys(t *testing.T) {
	lib := redactLib(t)
	for _, k := range sharedCredentialKeys {
		out, err := exec.Command("bash", "-c", `source "$0"; shopt -s nocasematch; [[ $1 =~ $SBK_SENSITIVE_KEY_RE ]]`, lib, k).CombinedOutput()
		assert.NoError(t, err, "SBK_SENSITIVE_KEY_RE: %s %s", k, out)
	}
	for _, k := range sharedPlainKeys {
		err := exec.Command("bash", "-c", `source "$0"; shopt -s nocasematch; [[ $1 =~ $SBK_SENSITIVE_KEY_RE ]]`, lib, k).Run()
		assert.Error(t, err, "SBK_SENSITIVE_KEY_RE: %s", k)
	}

	// sbk_mask_text, in the "key = value" and "key: value" forms
	var text strings.Builder
	for _, k := range append(append([]string{}, sharedCredentialKeys...), sharedPlainKeys...) {
		text.WriteString(k + " = " + keySyncValue + "\n" + k + ": " + keySyncValue + "\n")
	}
	f := filepath.Join(t.TempDir(), "app.conf")
	require.NoError(t, os.WriteFile(f, []byte(text.String()), 0644))
	out, err := exec.Command("bash", "-c", `export SUPPORT_BUNDLE_REDACT=true; source "$0" && sbk_mask_text "$1"`, lib, f).CombinedOutput()
	require.NoError(t, err, string(out))
	b, err := os.ReadFile(f)
	require.NoError(t, err)
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		key := strings.TrimSpace(strings.FieldsFunc(line, func(r rune) bool { return r == '=' || r == ':' })[0])
		plain := false
		for _, p := range sharedPlainKeys {
			plain = plain || p == key
		}
		if plain {
			assert.Contains(t, line, keySyncValue, "sbk_mask_text masked a plain key")
		} else {
			assert.NotContains(t, line, keySyncValue, "sbk_mask_text kept a credential key")
		}
	}
}
