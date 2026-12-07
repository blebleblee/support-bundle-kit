package collectors

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"

	"github.com/rancher/support-bundle-kit/pkg/manager/secretscan"
)

// Credential values are assembled at run time so the repository holds no
// credential-shaped literals (push protection, other scanners).
func rp(s string, n int) string { return strings.Repeat(s, n) }

func b64url(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

var (
	cPassword   = "Hunter2" + "Pw!" + "x9"
	cToken      = "tK" + rp("9fQ", 8)
	cAWSID      = "AK" + "IA" + "Z7XV2MNB4TPQ3EGR"
	cAWSSecret  = "wJal" + rp("rXUt", 8)
	cJWT        = b64url(`{"alg":"RS256","kid":"x"}`) + "." + b64url(`{"sub":"system:serviceaccount:a:b","iss":"k"}`) + "." + rp("Sg_9", 6)
	cGH         = "gh" + "p_" + rp("Q7r2", 9)
	cRancherTok = "token-" + "zq9xk" + ":" + rp("m4", 27)
	cRancherKC  = "kubeconfig-" + "u-ab1cd2efg" + ":" + rp("h7", 27)
	cSlackHook  = "https://hooks.slack.com/services/" + "T0AB12CD3/B0EF45GH6/" + rp("Zz9", 8)
	cBearer     = rp("Bx7", 10)
	cProxyPw    = "pr0xy" + "Pa55"
	cDBPw       = "dbPa" + "55w0rd"
	cGitPw      = "g1tPa" + "55"
	cAppPw      = "s3cr3t" + "AppPw"
	cS3Secret   = "s3Sec" + rp("Kk1", 6)
	cOIDCSecret = "Oidc" + rp("Cs7", 6)
	cAppliedPw  = "Appl1ed" + "Pw"
)

type corpusCase struct {
	name   string
	gv     string
	kind   string
	item   map[string]interface{}
	secret string
}

func meta(extra map[string]interface{}) map[string]interface{} {
	m := map[string]interface{}{"name": "obj", "namespace": "ns"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func podWith(container map[string]interface{}) map[string]interface{} {
	container["name"] = "c"
	container["image"] = "registry.example.com/app:1.0"
	return map[string]interface{}{"metadata": meta(nil), "spec": map[string]interface{}{"containers": []interface{}{container}}}
}

func lastApplied(t *testing.T, obj map[string]interface{}) string {
	b, err := json.Marshal(obj)
	require.NoError(t, err)
	return string(b)
}

func credentialCorpus(t *testing.T) []corpusCase {
	return []corpusCase{
		{name: "annotation with credential key", gv: "apps/v1", kind: "Deployment", secret: cToken,
			item: map[string]interface{}{"metadata": meta(map[string]interface{}{"annotations": map[string]interface{}{"example.com/api-token": cToken}})}},
		{name: "annotation with URL credentials", gv: "v1", kind: "Service", secret: cGitPw,
			item: map[string]interface{}{"metadata": meta(map[string]interface{}{"annotations": map[string]interface{}{"example.com/repo": "https://deploy:" + cGitPw + "@git.example.com/org/repo.git"}})}},
		{name: "last-applied-configuration of a Secret", gv: "v1", kind: "ConfigMap", secret: cAppliedPw,
			item: map[string]interface{}{"metadata": meta(map[string]interface{}{"annotations": map[string]interface{}{
				"kubectl.kubernetes.io/last-applied-configuration": lastApplied(t, map[string]interface{}{"apiVersion": "v1", "kind": "Secret", "stringData": map[string]interface{}{"password": cAppliedPw}}),
			}})}},
		{name: "last-applied-configuration with env password", gv: "apps/v1", kind: "Deployment", secret: cDBPw,
			item: map[string]interface{}{"metadata": meta(map[string]interface{}{"annotations": map[string]interface{}{
				"kubectl.kubernetes.io/last-applied-configuration": lastApplied(t, podWith(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "DB_PASSWORD", "value": cDBPw}}})),
			}})}},
		{name: "env password", gv: "v1", kind: "Pod", secret: cDBPw,
			item: podWith(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "POSTGRES_PASSWORD", "value": cDBPw}}})},
		{name: "env AWS secret access key", gv: "v1", kind: "Pod", secret: cAWSSecret,
			item: podWith(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "AWS_SECRET_ACCESS_KEY", "value": cAWSSecret}}})},
		{name: "env AWS access key id (reported by scan)", gv: "v1", kind: "Pod", secret: cAWSID,
			item: podWith(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "AWS_ACCESS_KEY_ID", "value": cAWSID}}})},
		{name: "env GitHub token", gv: "v1", kind: "Pod", secret: cGH,
			item: podWith(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "GH_PAT", "value": cGH}}})},
		{name: "env proxy URL with credentials", gv: "v1", kind: "Pod", secret: cProxyPw,
			item: podWith(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "HTTPS_PROXY", "value": "http://proxyuser:" + cProxyPw + "@proxy.example.com:3128"}}})},
		{name: "env database URL", gv: "v1", kind: "Pod", secret: cDBPw,
			item: podWith(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "DATABASE_URL", "value": "postgres://app:" + cDBPw + "@db:5432/app"}}})},
		{name: "args --password value", gv: "v1", kind: "Pod", secret: cPassword,
			item: podWith(map[string]interface{}{"args": []interface{}{"--password", cPassword}})},
		{name: "args --token=", gv: "v1", kind: "Pod", secret: cToken,
			item: podWith(map[string]interface{}{"args": []interface{}{"--token=" + cToken}})},
		{name: "shell command with bearer header (reported by scan)", gv: "v1", kind: "Pod", secret: cBearer,
			item: podWith(map[string]interface{}{"command": []interface{}{"sh", "-c", `curl -H "Authorization: Bearer ` + cBearer + `" https://api.example.com`}})},
		{name: "CRD spec nested credentials", gv: "backup.example.io/v1", kind: "Target", secret: cS3Secret,
			item: map[string]interface{}{"metadata": meta(nil), "spec": map[string]interface{}{"s3": map[string]interface{}{"endpoint": "https://s3.example.com", "secretAccessKey": cS3Secret}}}},
		{name: "CRD spec JWT under neutral key (reported by scan)", gv: "example.io/v1", kind: "Agent", secret: cJWT,
			item: map[string]interface{}{"metadata": meta(nil), "spec": map[string]interface{}{"registration": cJWT}}},
		{name: "Rancher AuthConfig client secret", gv: "management.cattle.io/v3", kind: "AuthConfig", secret: cOIDCSecret,
			item: map[string]interface{}{"metadata": map[string]interface{}{"name": "keycloakoidc"}, "clientId": "rancher", "clientSecret": cOIDCSecret}},
		{name: "Rancher Setting http proxy with credentials", gv: "management.cattle.io/v3", kind: "Setting", secret: cProxyPw,
			item: map[string]interface{}{"metadata": map[string]interface{}{"name": "http-proxy"}, "value": "http://u:" + cProxyPw + "@proxy:3128", "default": ""}},
		{name: "Rancher API token in a ConfigMap (reported by scan)", gv: "v1", kind: "ConfigMap", secret: cRancherTok,
			item: map[string]interface{}{"metadata": meta(nil), "data": map[string]interface{}{"cli.json": `{"token":"` + cRancherTok + `"}`}}},
		{name: "Slack webhook in alertmanager config (reported by scan)", gv: "v1", kind: "ConfigMap", secret: cSlackHook,
			item: map[string]interface{}{"metadata": meta(nil), "data": map[string]interface{}{"alertmanager.yaml": "receivers:\n- slack_configs:\n  - api_url: " + cSlackHook + "\n"}}},
		// Rancher kubeconfig tokens are "kubeconfig-u-xxxxx:<secret>" (or
		// kubeconfig-user-...), the rancher-api-token rule only knows "token-",
		// and the kubeconfig-credential rule only runs on nodes/ files.
		{name: "Rancher kubeconfig token inside a ConfigMap kubeconfig", gv: "v1", kind: "ConfigMap", secret: cRancherKC,
			item: map[string]interface{}{"metadata": meta(nil), "data": map[string]interface{}{"config": "apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user:\n    token: " + cRancherKC + "\n"}}},
		// Free-form data (ConfigMap data, embedded application config) is
		// neither redacted nor scanned for key: value credentials.
		{name: "password line in embedded application config", gv: "v1", kind: "ConfigMap", secret: cAppPw,
			item: map[string]interface{}{"metadata": meta(nil), "data": map[string]interface{}{"application.yaml": "spring:\n  datasource:\n    username: app\n    password: " + cAppPw + "\n"}}},
	}
}

// collectAndScan redacts the list like the collector, writes it like the
// bundle and runs the secret scan on it.
func collectAndScan(t *testing.T, c corpusCase) (string, *secretscan.Result) {
	t.Helper()
	raw, err := json.Marshal(map[string]interface{}{"kind": "List", "apiVersion": "v1", "metadata": map[string]interface{}{}, "items": []interface{}{c.item}})
	require.NoError(t, err)
	parsed, err := (common{redact: true}).toObjCommon(raw, c.gv, c.kind)
	require.NoError(t, err)
	out, err := yaml.Marshal(parsed.Data())
	require.NoError(t, err)

	root := t.TempDir()
	p := filepath.Join(root, "yamls", "namespaced", "ns", "x.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0755))
	require.NoError(t, os.WriteFile(p, out, 0644))
	res, err := secretscan.Scan(root, secretscan.DefaultOptions)
	require.NoError(t, err)
	return string(out), res
}

// reported reports whether the scan has a finding on a line of out that
// holds secret (findings carry no part of the value, only file and line).
func reported(res *secretscan.Result, out, secret string) bool {
	for i, l := range strings.Split(out, "\n") {
		if !strings.Contains(l, secret) {
			continue
		}
		for _, f := range res.Findings {
			if f.Line == i+1 {
				return true
			}
		}
	}
	return false
}

func TestCredentialCorpusIsRedactedOrReported(t *testing.T) {
	for _, c := range credentialCorpus(t) {
		c := c
		t.Run(c.name, func(t *testing.T) {
			out, res := collectAndScan(t, c)
			if strings.Contains(out, c.secret) {
				assert.True(t, reported(res, out, c.secret), "credential left in the bundle and not reported by the scan:\n%s", out)
			}
		})
	}
}

// Benign values that look a bit like credentials: they must stay as they are
// and must not be reported.
func TestBenignCorpusIsKeptAndNotReported(t *testing.T) {
	awsExample := "AK" + "IA" + "IOSFODNN7EXAMPLE"
	notJWT := "eyJ" + rp("Q", 20) + ".eyJ" + rp("R", 20) + "." + rp("S", 20)
	item := map[string]interface{}{
		"metadata": meta(map[string]interface{}{"annotations": map[string]interface{}{
			"cattle.io/status":                          `{"Conditions":[{"Type":"Ready","Status":"True"}]}`,
			"cert-manager.io/issuer":                    "letsencrypt-prod",
			"field.cattle.io/publicEndpoints":           `[{"port":443,"protocol":"TCP"}]`,
			"example.com/token-bucket":                  "100rps",
			"meta.helm.sh/release-name":                 "rancher",
			"kubernetes.io/service-account.name":        "default",
			"management.cattle.io/token-hash-algorithm": "sha256",
		}}),
		"spec": map[string]interface{}{
			"secretName":                   "tls-rancher-ingress",
			"tokenSecretRef":               map[string]interface{}{"name": "tok", "key": "token"},
			"privateKeySecretRef":          map[string]interface{}{"name": "letsencrypt-account-key"},
			"credentialSecret":             "cattle-global-data:cc-abcde",
			"kubeconfig":                   "/etc/rancher/k3s/k3s.yaml",
			"passwordPolicy":               "strong",
			"automountServiceAccountToken": false,
			"backupTarget":                 "s3://backups@us-east-1/",
			"repo":                         "https://github.com/rancher/fleet-examples",
			"sshRepo":                      "ssh://git@github.com/org/repo.git",
			"image":                        "registry.example.com/app@sha256:" + rp("ab", 32),
			"uid":                          "0f8fad5b-d9cb-469f-a165-70867728950e",
			"docs":                         "set AWS_ACCESS_KEY_ID, e.g. " + awsExample,
			"opaque":                       notJWT,
			"pem":                          "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
			"note":                         "Bearer tokens expire after 1h; Authorization header is required",
			"ghost":                        "ghost_town ghp_short",
			"tokenTTL":                     "3600",
			"env": []interface{}{
				map[string]interface{}{"name": "TOKEN_FILE", "value": "/var/run/secrets/kubernetes.io/serviceaccount/token"},
				map[string]interface{}{"name": "SECRET_NAME", "value": "my-secret"},
				map[string]interface{}{"name": "LOG_LEVEL", "value": "debug"},
			},
			"args": []interface{}{"--kubeconfig=/etc/kubeconfig", "--secure-port=6443", "--v=2"},
		},
	}
	out, res := collectAndScan(t, corpusCase{gv: "example.io/v1", kind: "Thing", item: item})
	for _, keep := range []string{"tls-rancher-ingress", "letsencrypt-account-key", "cattle-global-data:cc-abcde", "/etc/rancher/k3s/k3s.yaml",
		"strong", "s3://backups@us-east-1/", "https://github.com/rancher/fleet-examples", "ssh://git@github.com/org/repo.git",
		"100rps", "letsencrypt-prod", "/var/run/secrets/kubernetes.io/serviceaccount/token", "my-secret", "--kubeconfig=/etc/kubeconfig",
		"0f8fad5b-d9cb-469f-a165-70867728950e", "rancher", "sha256", "3600"} {
		assert.Contains(t, out, keep)
	}
	assert.Empty(t, res.Findings, "benign values must not be reported:\n%s", out)
}

// Flags whose name contains a credential word but whose value is a file path
// (kube-apiserver --token-auth-file, kubelet
// --image-credential-provider-config) keep the path, as key: value fields do
// (looksLikeRef).
func TestCredentialFlagsWithPathValuesAreKept(t *testing.T) {
	args := []interface{}{"--token-auth-file=/etc/tokens.csv", "--image-credential-provider-config=/etc/rancher/credconfig.yaml",
		"--image-credential-provider-bin-dir=/opt/credential-bin", "--client-secret-file=/run/oidc/secret"}
	out, _ := collectAndScan(t, corpusCase{gv: "v1", kind: "Pod", item: podWith(map[string]interface{}{"args": args})})
	for _, a := range args {
		assert.Contains(t, out, a.(string))
	}
}
