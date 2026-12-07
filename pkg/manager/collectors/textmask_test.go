package collectors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
)

// Values are assembled at run time (see redaction_corpus_test.go).
var (
	tmAWS = "wJal" + strings.Repeat("rXUt", 9)
	tmPw  = "Pw" + "9x" + "Hunter"
)

func TestMaskLine(t *testing.T) {
	cases := []struct{ in, want string }{
		{"export AWS_SECRET_ACCESS_KEY=" + tmAWS + " && run", "export AWS_SECRET_ACCESS_KEY=*** && run"},
		{"password=" + tmPw, "password=***"},
		{"DB_PASS=" + tmPw + " ./start", "DB_PASS=*** ./start"},
		{`{"user":"a","password":"` + tmPw + `"}`, `{"user":"a","password":"***"}`},
		{"  password: " + tmPw, "  password: ***"},
		{"db.passphrase = " + tmPw, "db.passphrase = ***"},
		{"connectionString=Server=x;Password=" + tmPw, "connectionString=***;Password=***"},
		{"run --token " + tmPw + " --v=2", "run --token *** --v=2"},
		{"--etcd-s3-secret-key-id=" + tmPw, "--etcd-s3-secret-key-id=***"},
		{`curl -H "Authorization: Basic ` + tmPw + `x" https://h`, `curl -H "Authorization: Basic ***" https://h`},
		{"git clone https://u:" + tmPw + "@git.example.com/r", "git clone https://***:***@git.example.com/r"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, maskLine(c.in), c.in)
	}
}

func TestMaskLineKeepsNonSecrets(t *testing.T) {
	for _, s := range []string{
		"passwordPolicy: strong",
		"tokenTTL=3600",
		"secretName: tls-rancher-ingress",
		"--token-auth-file=/etc/tokens.csv",
		"--token-ttl=24h",
		"password: ${DB_PASSWORD}",
		"password=$(cat /run/pw)",
		"password: '***'",
		"token expired, refreshing",
		"time=2026-01-01T10:00:00Z level=info msg=started",
		"Bearer tokens expire after 1h",
		"credentialSecret: cattle-global-data:cc-abcde",
		"bypass=true",
	} {
		assert.Equal(t, s, maskLine(s), s)
	}
}

func TestMaskTextMultiLine(t *testing.T) {
	in := "spring:\n  datasource:\n    username: app\n    password: " + tmPw + "\n"
	assert.Equal(t, "spring:\n  datasource:\n    username: app\n    password: ***\n", MaskText(in))
}

func TestCopyMaskedStreamsLines(t *testing.T) {
	long := strings.Repeat("a", maxMaskLine+10)
	in := "2026-01-01T00:00:00Z password=" + tmPw + "\nplain\n" + long + "\nlast token=" + tmPw
	var out bytes.Buffer
	n, err := CopyMasked(&out, strings.NewReader(in))
	require.NoError(t, err)
	assert.Equal(t, int64(out.Len()), n)
	got := out.String()
	assert.NotContains(t, got, tmPw)
	assert.Contains(t, got, "2026-01-01T00:00:00Z password=***\nplain\n")
	assert.True(t, strings.HasSuffix(got, "\nlast token=***"))
	assert.Contains(t, got, long)
}

func TestSensitiveKeyFalsePositives(t *testing.T) {
	for _, k := range []string{"passwordPolicy", "tokenTTL", "secretName", "passwordMinLength", "bypass", "compass", "tokenSecretRef", "passwordSecretRef"} {
		assert.False(t, isSensitiveKey(k), k)
	}
	for _, k := range []string{"credential", "DB_PASS", "passphrase", "accountKey", "encryptionKey", "connectionString",
		"cloudConfig", "cloud-config", "htpasswd", ".dockerconfigjson", "adminPasswordEncrypted", "storageAccountKey"} {
		assert.True(t, isSensitiveKey(k), k)
	}
}

func TestRedactPodCommandAndLastApplied(t *testing.T) {
	cmd := `export AWS_SECRET_ACCESS_KEY=` + tmAWS + `; aws s3 ls`
	raw := `{"items":[{"metadata":{"name":"p","annotations":{"kubectl.kubernetes.io/last-applied-configuration":` +
		jsonQuote(`{"kind":"Pod","spec":{"containers":[{"name":"c","command":["sh","-c",`+jsonQuote(cmd)+`]}]}}`) + `}},
		"spec":{"containers":[{"name":"c","command":["sh","-c",` + jsonQuote(cmd) + `],"args":["password=` + tmPw + `"]}]}}]}`
	list := parseList(t, raw, "v1", "Pod")
	b, err := yamlMarshal(list)
	require.NoError(t, err)
	assert.NotContains(t, b, tmAWS)
	assert.NotContains(t, b, tmPw)
	assert.Contains(t, b, "AWS_SECRET_ACCESS_KEY=***")
}

func TestRedactCatalogAppNotesAndChartValues(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"a"},"spec":{"chart":{"metadata":{"name":"x"},"values":{"adminPassword":"p"}},
		"info":{"notes":"admin password: ` + tmPw + `","readme":"r"},"values":{"a":"b"}}}]}`
	item := firstItem(t, parseList(t, raw, "catalog.cattle.io/v1", "App"))
	spec := item["spec"].(map[string]interface{})
	_, hasValues := spec["chart"].(map[string]interface{})["values"]
	assert.False(t, hasValues)
	assert.Equal(t, RedactedValue, spec["info"].(map[string]interface{})["notes"], "chart notes print passwords in prose: replaced")
	assert.Equal(t, "r", spec["info"].(map[string]interface{})["readme"])
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func yamlMarshal(v interface{}) (string, error) {
	b, err := yaml.Marshal(v)
	return string(b), err
}

// Container logs are collected with timestamps, node logs carry a
// syslog prefix: every line of a logged private key starts with it.
func TestCopyMaskedTimestampedPEM(t *testing.T) {
	for name, prefix := range map[string]string{
		"rfc3339":      "2026-12-05T10:00:00.123456789Z ",
		"rfc3339 zone": "2026-12-05T10:00:00+01:00 ",
		"syslog":       "Dec  5 10:00:00 node-a app[123]: ",
	} {
		in := prefix + "loading key\n" + prefix + "-----BEGIN RSA PRIVATE KEY-----\n" + prefix + lkKey + "\n" +
			prefix + lkKey2 + "\n" + prefix + "AB==\n" + prefix + "-----END RSA PRIVATE KEY-----\n" + prefix + "done\n"
		var out bytes.Buffer
		_, err := CopyMasked(&out, strings.NewReader(in))
		require.NoError(t, err)
		got := out.String()
		assert.NotContains(t, got, lkKey, name)
		assert.NotContains(t, got, lkKey2, name)
		assert.NotContains(t, got, "AB==", name)
		assert.Contains(t, got, prefix+"***\n", name)
		assert.Equal(t, strings.Count(in, "\n"), strings.Count(got, "\n"), "%s: no line is dropped", name)
		assert.Contains(t, got, prefix+"done\n", name)
	}
}

// After a BEGIN line without END, body-like lines are masked
// (never dropped) until the first line that is no key body.
func TestPEMStateEndsAtNonBodyAndNeverDrops(t *testing.T) {
	var b strings.Builder
	b.WriteString("-----BEGIN PRIVATE KEY-----\n")
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&b, "word%d\n", i)
	}
	b.WriteString("a log line\nword150\n")
	got := MaskText(b.String())
	lines := strings.Split(got, "\n")
	assert.Len(t, lines, 154)
	assert.Equal(t, "***", lines[1])
	assert.Equal(t, "***", lines[150])
	assert.Equal(t, "a log line", lines[151])
	assert.Equal(t, "word150", lines[152], "the PEM state ended at the non-body line")
}

// Masking is linear in the line length: eight times the input takes about
// eight times as long (a quadratic pattern would take 64 times). Compared
// with itself rather than with a fixed time limit, so a slow or loaded
// runner (-race) does not fail it.
func TestMaskLineIsLinear(t *testing.T) {
	fastest := func(line string) time.Duration {
		best := time.Duration(math.MaxInt64)
		for i := 0; i < 3; i++ {
			start := time.Now()
			_ = maskLine(line)
			best = min(best, time.Since(start))
		}
		return max(best, time.Millisecond)
	}
	for name, unit := range map[string]string{
		"ab:":          "ab:",
		"key path":     "token:/",
		"flags":        "--a=",
		"quoted nests": `x:"`,
	} {
		small := fastest(strings.Repeat(unit, 40000))
		large := fastest(strings.Repeat(unit, 320000))
		ratio := float64(large) / float64(small)
		assert.Less(t, ratio, 24.0, "%s: 8x input took %.1fx as long (%s vs %s)", name, ratio, large, small)
	}
}

// A credential across the chunk boundary of an over-long line is
// masked whole.
func TestCopyMaskedLongLineBoundary(t *testing.T) {
	secret := "SECRETVALUE" + strings.Repeat("Q", 40)
	for _, off := range []int{-30, -12, -9, -3, 0, 5} {
		pad := strings.Repeat("x", maxMaskLine-len(" password=")+off) + " password="
		in := pad + secret + " tail\n"
		var out bytes.Buffer
		_, err := CopyMasked(&out, strings.NewReader(in))
		require.NoError(t, err)
		got := out.String()
		assert.NotContains(t, got, "QQQQQQQQ", "offset %d", off)
		assert.NotContains(t, got, "ECRETVAL", "offset %d", off)
		assert.True(t, strings.HasSuffix(got, " password=*** tail\n"), "offset %d", off)
	}
}

// Values that are not credentials.
func TestMaskLineKeepsNonCredentials(t *testing.T) {
	for _, s := range []string{
		"--authentication-token-webhook-cache-ttl=2m0s",
		"--token-ttl=24h0m0s",
		"--token-ttl 1h30m",
		`kind Secret: "x" is invalid`,
		`failed to fetch token: "default" not found`,
		"credentials=none",
		"docker run -p3306:3306 mysql:8",
		"docker run -p 8080:80 mariadb",
	} {
		assert.Equal(t, s, maskLine(s), s)
	}
	assert.Equal(t, `password: "***" is invalid`, maskLine(`password: "Hunter2!x" is invalid`), "a value that is no name is masked")
	assert.Equal(t, "auth: *** returned 401", maskLine("auth: server returned 401"), "auth masks every value but scheme and error words")
	assert.Equal(t, `{"auth":"***"}`, maskLine(`{"auth":"`+lkTok+`"}`))
	assert.Equal(t, "mysql -p***", maskLine("mysql -pS3cret"))
}

// A key body longer than any line cap is masked to its last line.
func TestPEMLongBodyMaskedWhole(t *testing.T) {
	var b strings.Builder
	b.WriteString("-----BEGIN RSA PRIVATE KEY-----\n")
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "%s%03d\n", lkKey, i)
	}
	b.WriteString("-----END RSA PRIVATE KEY-----\nafter\n")
	in := b.String()
	for name, got := range map[string]string{"MaskText": MaskText(in), "CopyMasked": copyMaskedString(t, in)} {
		assert.NotContains(t, got, lkKey, name)
		assert.Equal(t, strings.Count(in, "\n"), strings.Count(got, "\n"), "%s: no line is dropped", name)
		assert.Equal(t, 200, strings.Count(got, "***\n"), name)
		assert.Contains(t, got, "-----END RSA PRIVATE KEY-----\nafter\n", name)
	}
}

// A JSON-escaped key on an over-long line is masked wherever the
// chunk boundary falls (in the BEGIN marker, in the body, in the END
// marker).
func TestCopyMaskedInlinePEMAcrossChunks(t *testing.T) {
	body := strings.Repeat(lkKey+`\n`, 80)
	key := `-----BEGIN RSA PRIVATE KEY-----\n` + body + `-----END RSA PRIVATE KEY-----\n`
	for _, off := range []int{-12, -5, 0, 3, 12, 16, 20, 25, 31, 33, 100, 2000, len(body) + 10, len(body) + 20, len(body) + 40} {
		pad := strings.Repeat(`{"a":"b", `, (maxMaskLine-off)/10-1)
		pad += strings.Repeat("x", maxMaskLine-off-len(pad)-10) + `"sshKey":"`
		in := pad + key + `","tail":"ok"}` + "\n"
		got := copyMaskedString(t, in)
		assert.NotContains(t, got, lkKey[4:30], "offset %d", off)
		assert.True(t, strings.HasSuffix(got, `","tail":"ok"}`+"\n"), "offset %d", off)
		assert.Equal(t, 1, strings.Count(got, "\n"), "offset %d", off)
	}
}

// A JSON value with no blanks near the cut is cut at , ; & or ".
func TestCopyMaskedCutsAtPunctuation(t *testing.T) {
	secret := "SECRETVALUE" + strings.Repeat("Q", 40)
	for _, off := range []int{-30, -12, -3, 0, 5} {
		pad := strings.Repeat(`"a":"b",`, (maxMaskLine+off)/8)
		in := pad + `"password":"` + secret + `","x":"y"}` + "\n"
		got := copyMaskedString(t, in)
		assert.NotContains(t, got, "ECRETVAL", "offset %d", off)
		assert.True(t, strings.HasSuffix(got, `"password":"***","x":"y"}`+"\n"), "offset %d", off)
	}
}

// CRI and klog prefixes before key bodies.
func TestPEMBodyAfterCRIAndKlogPrefix(t *testing.T) {
	for name, prefix := range map[string]string{
		"cri":        "2026-12-05T10:00:00.123456789Z stdout F ",
		"cri stderr": "2026-12-05T10:00:00.123456789+01:00 stderr P ",
		"klog":       "I1205 10:00:00.000000       1 x.go:1] ",
		"ts klog":    "2026-12-05T10:00:00Z E1205 10:00:00.123456   42 pkg/y.go:123] ",
	} {
		in := prefix + "-----BEGIN PRIVATE KEY-----\n" + prefix + lkKey + "\n" + prefix + "-----END PRIVATE KEY-----\n"
		got := copyMaskedString(t, in)
		assert.NotContains(t, got, lkKey, name)
		assert.Contains(t, got, prefix+"***\n", name)
	}
}

// Auth values and quoted passwords before prose.
func TestMaskLineAuthAndPasswordProse(t *testing.T) {
	assert.Equal(t, "auth: ***", maskLine("auth: hunter2!"))
	assert.Equal(t, `password: "***" is invalid`, maskLine(`password: "hunter2" is invalid`))
	assert.Equal(t, `passwd: "***" was rejected`, maskLine(`passwd: "letmein" was rejected`))
	for _, s := range []string{
		"auth: none", "auth: basic", "auth: Bearer", "auth: true", "auth: false",
		"auth: required", "auth: optional", "auth: failed", "auth: unauthorized",
		`failed to fetch token: "default" not found`,
		`kind Secret: "x" is invalid`,
		`secretName: "registry-creds" not found`,
	} {
		assert.Equal(t, s, maskLine(s), s)
	}
}

func copyMaskedString(t *testing.T, in string) string {
	t.Helper()
	var out bytes.Buffer
	_, err := CopyMasked(&out, strings.NewReader(in))
	require.NoError(t, err)
	return out.String()
}
