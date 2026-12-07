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

// Node config redaction corpus: runs sbk_mask_yaml / sbk_mask_text from
// hack/sbk-redact-lib.sh on k3s/rke2 config.yaml, registries.yaml and
// INI/TOML style files. Values are assembled at run time.

func maskWith(t *testing.T, fn, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	f := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(f, []byte(content), 0644))
	cmd := exec.Command("/bin/bash", "-c", `export SUPPORT_BUNDLE_REDACT=true; source "$1"; `+fn+` "$2"`, "bash",
		filepath.Join(repoRoot(t), "hack", "sbk-redact-lib.sh"), f)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	b, err := os.ReadFile(f)
	require.NoError(t, err, "the file was removed: %s", out)
	return string(b)
}

// requireYq skips a test that needs yq when it is not installed, or fails
// it when SBK_REQUIRE_YQ is set (the build image has yq, so CI never skips).
func requireYq(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("yq"); err != nil {
		if os.Getenv("SBK_REQUIRE_YQ") != "" {
			t.Fatal("yq not installed, but SBK_REQUIRE_YQ is set")
		}
		t.Skip("yq not installed")
	}
}

var (
	nToken      = "K10" + strings.Repeat("c0ffee", 8) + "::server:" + strings.Repeat("ab", 16)
	nAgentToken = "agt" + strings.Repeat("Q1", 10)
	nS3Secret   = "s3s" + strings.Repeat("Ws9", 8)
	nS3Access   = "AK" + "IA" + "Q3EGRZ7XV2MNB4TP"
	nDBPw       = "dbP" + "w0rd" + "77"
	nOIDC       = "oidc" + strings.Repeat("Sx", 8)
	nRegPw      = "regP" + "ass" + "99"
	nRegAuth    = "cmVndXNlcjpy" + "ZWdQYXNzOTk="
	nIdToken    = "idT" + strings.Repeat("k4", 9)
	nMirrorPw   = "mirr" + "orPw5"
	nRegFlagPw  = "flag" + "Pw" + "12"
)

func TestNodeConfigYAMLCorpus(t *testing.T) {
	requireYq(t)
	config := `token: ` + nToken + `
agent-token: ` + nAgentToken + `
server: https://10.0.0.1:9345
etcd-s3: true
etcd-s3-bucket: snapshots
etcd-s3-access-key: ` + nS3Access + `
etcd-s3-secret-key: ` + nS3Secret + `
datastore-endpoint: postgres://k3s:` + nDBPw + `@db.example.com:5432/k3s
token-file: /var/lib/rancher/rke2/server/token
secrets-encryption: true
write-kubeconfig-mode: "0644"
tls-san:
  - rancher.example.com
node-label:
  - "env=prod"
kube-apiserver-arg:
  - "oidc-client-secret=` + nOIDC + `"
  - "service-account-key-file=/var/lib/rancher/sa.key"
  - "audit-log-maxage=30"
kubelet-arg:
  - "--registry-password=` + nRegFlagPw + `"
  - "max-pods=250"
`
	out := maskWith(t, "sbk_mask_yaml", "config.yaml", config)
	for _, s := range []string{nToken, nAgentToken, nS3Access, nS3Secret, nDBPw, nOIDC, nRegFlagPw} {
		assert.NotContains(t, out, s)
	}
	for _, keep := range []string{"server: https://10.0.0.1:9345", "etcd-s3-bucket: snapshots", "/var/lib/rancher/rke2/server/token",
		"secrets-encryption: true", `write-kubeconfig-mode: "0644"`, "rancher.example.com", "env=prod",
		"service-account-key-file=/var/lib/rancher/sa.key", "audit-log-maxage=30", "max-pods=250", "etcd-s3: true"} {
		assert.Contains(t, out, keep)
	}

	registries := `mirrors:
  docker.io:
    endpoint:
      - "https://mirror:` + nMirrorPw + `@mirror.example.com"
configs:
  "registry.example.com":
    auth:
      username: reguser
      password: ` + nRegPw + `
      auth: ` + nRegAuth + `
      identitytoken: ` + nIdToken + `
    tls:
      cert_file: /etc/certs/client.pem
      key_file: /etc/certs/client-key.pem
      ca_file: /etc/certs/ca.pem
      insecure_skip_verify: true
`
	out = maskWith(t, "sbk_mask_yaml", "registries.yaml", registries)
	for _, s := range []string{nRegPw, nRegAuth, nIdToken, nMirrorPw} {
		assert.NotContains(t, out, s)
	}
	for _, keep := range []string{"username: reguser", "/etc/certs/client.pem", "/etc/certs/client-key.pem", "/etc/certs/ca.pem",
		"insecure_skip_verify: true", "mirror.example.com", "docker.io"} {
		assert.Contains(t, out, keep)
	}
}

func TestNodeConfigTextCorpus(t *testing.T) {
	conf := `[Global]
username = admin
password = ` + nRegPw + `
secret-key=` + nS3Secret + `
url = https://user:` + nMirrorPw + `@vcenter.example.com/sdk
insecure-flag = 1
datacenters = dc1
cert-path = /etc/ssl/ca.pem
args = --token=` + nAgentToken + ` --v=2
`
	out := maskWith(t, "sbk_mask_text", "cloud.conf", conf)
	for _, s := range []string{nRegPw, nS3Secret, nMirrorPw, nAgentToken} {
		assert.NotContains(t, out, s)
	}
	for _, keep := range []string{"username = admin", "insecure-flag = 1", "datacenters = dc1", "cert-path = /etc/ssl/ca.pem", "--v=2", "vcenter.example.com"} {
		assert.Contains(t, out, keep)
	}
}

// The node masks know underscore keys and `auth` in every form:
//   - sbk_mask_text masks `auth = "<b64>"` and `Authorization = "Basic ..."`
//     (containerd config.toml registry auth, hosts.toml headers) and
//     underscore keys (api_key, access_key, private_key);
//   - sbk_mask_yaml (SBK_SENSITIVE_KEY_RE) masks api_key and access_key.
func TestNodeConfigTomlRegistryAuth(t *testing.T) {
	toml := `[plugins."io.containerd.grpc.v1.cri".registry.configs."reg.example.com".auth]
  username = "reguser"
  password = "` + nRegPw + `"
  auth = "` + nRegAuth + `"
[host."https://mirror.example.com".header]
  Authorization = "Basic ` + nRegAuth + `"
`
	out := maskWith(t, "sbk_mask_text", "config.toml", toml)
	assert.NotContains(t, out, nRegPw)
	assert.NotContains(t, out, nRegAuth)
	assert.Contains(t, out, `username = "reguser"`)
}

func TestNodeConfigUnderscoreKeys(t *testing.T) {
	text := "api_key = " + nIdToken + "\naccess_key: " + nS3Access + "\nprivate_key=" + nAgentToken + "\n"
	out := maskWith(t, "sbk_mask_text", "app.conf", text)
	for _, s := range []string{nIdToken, nS3Access, nAgentToken} {
		assert.NotContains(t, out, s, "sbk_mask_text")
	}
	requireYq(t)
	out = maskWith(t, "sbk_mask_yaml", "app.yaml", "api_key: "+nIdToken+"\naccess_key: "+nS3Access+"\n")
	for _, s := range []string{nIdToken, nS3Access} {
		assert.NotContains(t, out, s, "sbk_mask_yaml")
	}
}
