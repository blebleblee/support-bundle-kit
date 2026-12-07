package secretscan

import (
	"archive/zip"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Planted values are assembled at run time so the repository itself does not
// contain credential-shaped strings (push protection, other scanners).
func rep(s string, n int) string { return strings.Repeat(s, n) }

var (
	pemKey     = "-----BEGIN " + "RSA PRIVATE KEY-----"
	ghToken    = "gh" + "p_" + rep("A1b2", 9)
	ghPAT      = "github" + "_pat_" + rep("x9", 41)
	awsKey     = "AK" + "IA" + "Q3EGRZ7XV2MNB4TP"
	awsExample = "AK" + "IA" + "IOSFODNN7EXAMPLE"
	slackTok   = "xo" + "xb-" + "1234567890-abcdefghijkl"
	rancherTok = "token-" + "ab1cd" + ":" + rep("q7", 26)
	jwt        = b64(`{"alg":"RS256","kid":"k1"}`) + "." + b64(`{"sub":"system:serviceaccount:ns:sa","aud":["x"]}`) + "." + rep("Sig_", 10)
	notJWT     = "eyJ" + rep("Q", 20) + ".eyJ" + rep("R", 20) + "." + rep("S", 20)
	bearerTok  = rep("Zt9", 10)
	kubeKey    = rep("LS0tLS1CRUdJTi", 3)
)

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0644))
}

func writeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	f, err := os.Create(path)
	require.NoError(t, err)
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, f.Close())
}

func kinds(res *Result) map[string][]string {
	out := map[string][]string{}
	for _, f := range res.Findings {
		out[f.Kind] = append(out[f.Kind], f.File)
	}
	return out
}

func TestScanFindsPlantedCredentialsWithoutLeakingThem(t *testing.T) {
	root := t.TempDir()
	write(t, root, "yamls/namespaced/ns/v1/configmaps.yaml", strings.Join([]string{
		"data:",
		"  key.pem: |",
		"    " + pemKey,
		"    MIIEow...",
		"  gh: " + ghToken,
		"  pat: " + ghPAT,
		"  aws: " + awsKey,
		"  awsdoc: " + awsExample,
		"  slack: " + slackTok,
		"  rancher: " + rancherTok,
		"  masked: '***'",
		"  token: " + bearerTok, // reported as a credential key/value (not as a kubeconfig credential)
	}, "\n")+"\n")
	write(t, root, "logs/ns/pod/app.log", strings.Join([]string{
		"2026-01-01 request sent",
		"GET /api Authorization: Bearer " + jwt,
		"header authorization=\"Bearer " + bearerTok + "\"",
		"Authorization: Bearer ***",
		"random " + notJWT,
		"mounted projected token " + jwt,
	}, "\n")+"\n")
	write(t, root, "logs/binary.log", "\x00\x01"+ghToken)
	writeZip(t, filepath.Join(root, "nodes", "node-a.zip"), map[string]string{
		"node-a/configs/etc/rancher/rke2/x.yaml": "users:\n- user:\n    client-key-data: " + kubeKey + "\n    token: " + bearerTok + "\n    password: '***'\n",
		"node-a/logs/kernel.log":                 "nothing here\n",
		"node-a/scc/scc_x.txz":                   ghToken,
	})

	res, err := Scan(root, Options{})
	require.NoError(t, err)
	k := kinds(res)

	assert.Equal(t, []string{"yamls/namespaced/ns/v1/configmaps.yaml"}, k[KindPrivateKey])
	assert.Len(t, k[KindGitHubToken], 2)
	assert.Len(t, k[KindAWSAccessKey], 1, "the documented AWS example key is not reported")
	assert.Len(t, k[KindSlackToken], 1)
	assert.Len(t, k[KindRancherToken], 1)
	assert.Equal(t, []string{"logs/ns/pod/app.log", "logs/ns/pod/app.log"}, k[KindJWT],
		"JWTs are reported (in the Bearer header once, as jwt; projected tokens too), random eyJ text is not")
	assert.Equal(t, []string{"logs/ns/pod/app.log"}, k[KindBearer])
	assert.Equal(t, []string{"nodes/node-a.zip!node-a/configs/etc/rancher/rke2/x.yaml", "nodes/node-a.zip!node-a/configs/etc/rancher/rke2/x.yaml"}, k[KindKubeconfigCred])
	assert.Equal(t, []string{"yamls/namespaced/ns/v1/configmaps.yaml"}, k[KindKeyValue])
	assert.Len(t, res.Findings, 12)
	assert.GreaterOrEqual(t, res.Skipped, 2, "binary log and txz are skipped")

	require.NoError(t, WriteReport(root, res))
	report, err := os.ReadFile(filepath.Join(root, ReportName))
	require.NoError(t, err)
	for _, v := range []string{ghToken, ghPAT, awsKey, slackTok, rancherTok, jwt, bearerTok, kubeKey, rancherTok[6:]} {
		assert.NotContains(t, string(report), v)
		assert.NotContains(t, string(report), v[:12], "not even a long prefix of a value is shown")
	}
	assert.NotContains(t, string(report), "sha256:", "no hash of a value is shown")
	assert.NotContains(t, string(report), "...", "no prefix of a value is shown")
	assert.Contains(t, string(report), "configmaps.yaml:3\tpem-private-key\tlength=")
	assert.Contains(t, string(report), "configmaps.yaml:5\tgithub-token\tlength=40\n")
	assert.Contains(t, string(report), "# findings: 12")
	assert.Contains(t, string(report), "# not scanned: supportconfig archive nodes/node-a.zip!node-a/scc/scc_x.txz")
	assert.Equal(t, []string{"nodes/node-a.zip!node-a/scc/scc_x.txz"}, res.SupportconfigArchives)

	// a second scan ignores its own report and finds the same
	res2, err := Scan(root, Options{})
	require.NoError(t, err)
	assert.Len(t, res2.Findings, 12)
}

func TestScanDoesNotModifyFiles(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.log", "Authorization: Bearer "+bearerTok+"\n")
	before, _ := os.ReadFile(filepath.Join(root, "a.log"))
	_, err := Scan(root, Options{})
	require.NoError(t, err)
	after, _ := os.ReadFile(filepath.Join(root, "a.log"))
	assert.Equal(t, before, after)
}

func TestScanLimits(t *testing.T) {
	root := t.TempDir()
	// the credential is past the per-file limit
	write(t, root, "big.log", rep("x", 4096)+"\n"+awsKey+"\n")
	for i := 0; i < 5; i++ {
		write(t, root, filepath.Join("more", string(rune('a'+i))+".log"), awsKey+"\n")
	}
	res, err := Scan(root, Options{MaxFileBytes: 1024, MaxTotalBytes: 1000})
	require.NoError(t, err)
	assert.Equal(t, 1, res.Truncated)
	assert.Equal(t, 5, res.NotScanned, "the total byte budget stops the scan after big.log")
	assert.Empty(t, res.Findings, "the key past the per-file limit is not read")

	res, err = Scan(root, Options{Timeout: time.Nanosecond})
	require.NoError(t, err)
	assert.Greater(t, res.NotScanned, 0, "the time budget stops the scan")
}

func TestVeryLongLinesAreBounded(t *testing.T) {
	root := t.TempDir()
	write(t, root, "long.log", rep("y", 3<<20)+"\n"+ghToken+"\n")
	res, err := Scan(root, Options{})
	require.NoError(t, err)
	require.Len(t, res.Findings, 1)
	assert.Equal(t, 2, res.Findings[0].Line)
}
