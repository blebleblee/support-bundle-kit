package collectors

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Credentials the line masker must catch, and prose it must leave alone. Values are assembled at run time.

var (
	lkPw   = "Pw" + "7q" + "Zebra"
	lkKey  = "MIIE" + strings.Repeat("pQIBAAKCAQEA", 4)
	lkKey2 = "AAAA" + strings.Repeat("B3NzaC1yc2", 4)
	lkSig  = "a1B2" + strings.Repeat("c3D4", 6)
	lkTok  = "x7" + strings.Repeat("kq9z", 10)
)

func pemBlock(sep string) string {
	return "-----BEGIN RSA PRIVATE KEY-----" + sep + lkKey + sep + lkKey2 + sep + "-----END RSA PRIVATE KEY-----"
}

func TestMaskLineLeaks(t *testing.T) {
	cases := []struct{ name, in, secret string }{
		{"pem json escaped", `{"privateKey":"` + pemBlock(`\n`) + `"}`, lkKey},
		{"pem json escaped second line", `{"privateKey":"` + pemBlock(`\n`) + `"}`, lkKey2},
		{"pem on one line", "key: " + pemBlock(" "), lkKey2},
		{"pem without end", `"tls.key":"-----BEGIN PRIVATE KEY-----\n` + lkKey, lkKey},
		{"pem ec", "-----BEGIN EC PRIVATE KEY-----" + lkKey + "-----END EC PRIVATE KEY-----", lkKey},
		{"json quoted with spaces", `{"password":"correct ` + lkPw + ` battery"}`, lkPw},
		{"yaml double quoted with comma", `password: "p@ss,` + lkPw + `;1"`, lkPw},
		{"yaml single quoted", "password: '" + lkPw + "'", lkPw},
		{"yaml single quoted with space", "password: 'a " + lkPw + "'", lkPw},
		{"env single quoted", "PASSWORD='" + lkPw + "'", lkPw},
		{"json escaped quotes", `{\"password\":\"a ` + lkPw + `\"}`, lkPw},
		{"from-literal", "kubectl create secret generic x --from-literal=password=" + lkPw, lkPw},
		{"env flag", "docker run --env=NPM_TOKEN=" + lkPw + " img", lkPw},
		{"helm set", "helm install x --set=auth.password=" + lkPw, lkPw},
		{"java opts", "JAVA_OPTS=-Dspring.datasource.password=" + lkPw, lkPw},
		{"nested pair", "opts: password=" + lkPw, lkPw},
		{"space separated flag", "etcd-snapshot s3 --etcd-s3-secret-key " + lkPw, lkPw},
		{"quoted flag value", `run --password "a ` + lkPw + `"`, lkPw},
		{"url empty user", "redis://:" + lkPw + "@redis:6379/0", lkPw},
		{"curl -u", "curl -u admin:" + lkPw + " https://x", lkPw},
		{"curl --user", "curl --user=admin:" + lkPw + " https://x", lkPw},
		{"mysql -p", "mysql -uroot -p" + lkPw + " db", lkPw},
		{"sshpass -p", "sshpass -p " + lkPw + " ssh root@h", lkPw},
		{"sshpass -p attached", "sshpass -p" + lkPw + " ssh root@h", lkPw},
		{"docker auth", `{"auths":{"reg.example.com":{"auth":"` + lkTok + `"}}}`, lkTok},
		{"chpasswd pipe", "echo 'root:" + lkPw + "' | chpasswd", lkPw},
		{"chpasswd inline list", `chpasswd: { expire: false, list: "root:` + lkPw + `\nadmin:` + lkTok + `" }`, lkTok},
		{"sshKeyContents", "sshKeyContents: " + lkTok, lkTok},
		{"customData", `"customData":"` + lkTok + `"`, lkTok},
		{"import url", "curl -sfL https://rancher.example.com/v3/import/" + lkTok + "_c-m-abc12.yaml | kubectl apply -f -", lkTok},
		{"elemental registration", "url: https://rancher.example.com/elemental/registration/" + lkTok, lkTok},
		{"sig param", "GET https://acct.blob.core.windows.net/c/b?sv=2020&sig=" + lkSig + "&se=1", lkSig},
		{"amz signature", "https://b.s3.amazonaws.com/k?X-Amz-Signature=" + lkSig, lkSig},
		{"amz credential", "https://b.s3.amazonaws.com/k?X-Amz-Credential=" + lkSig + "&X-Amz-Date=1", lkSig},
		{"amz security token", "https://b.s3.amazonaws.com/k?a=1&X-Amz-Security-Token=" + lkSig, lkSig},
		{"access_token param", "https://h/cb?access_token=" + lkSig, lkSig},
	}
	for _, c := range cases {
		got := maskLine(c.in)
		assert.NotContains(t, got, c.secret, "%s: %s", c.name, got)
	}
}

func TestMaskLineKeepsShapes(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"password":"correct ` + lkPw + ` battery"}`, `{"password":"***"}`},
		{"password: '" + lkPw + "' # x", "password: '***' # x"},
		{"--from-literal=password=" + lkPw, "--from-literal=password=***"},
		{"--set=auth.password=" + lkPw + ",user=a", "--set=auth.password=***,user=a"},
		{"redis://:" + lkPw + "@redis:6379/0", "redis://***:***@redis:6379/0"},
		{"curl -u admin:" + lkPw + " https://x", "curl -u admin:*** https://x"},
		{"https://r.example.com/v3/import/" + lkTok + "_c-m-abc12.yaml", "https://r.example.com/v3/import/***_c-m-abc12.yaml"},
		{"https://h/k?X-Amz-Signature=" + lkSig + "&a=1", "https://h/k?X-Amz-Signature=***&a=1"},
		{`{"privateKey":"` + pemBlock(`\n`) + `"}`, `{"privateKey":"-----BEGIN RSA PRIVATE KEY-----***-----END RSA PRIVATE KEY-----"}`},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, maskLine(c.in), c.in)
	}
}

func TestMaskTextMultiLinePEM(t *testing.T) {
	in := "tls:\n  key: |\n    -----BEGIN PRIVATE KEY-----\n    " + lkKey + "\n    " + lkKey2 + "\n    -----END PRIVATE KEY-----\n  name: x\n"
	got := MaskText(in)
	assert.NotContains(t, got, lkKey)
	assert.NotContains(t, got, lkKey2)
	assert.Equal(t, "tls:\n  key: |\n    -----BEGIN PRIVATE KEY-----\n    ***\n    ***\n    -----END PRIVATE KEY-----\n  name: x\n", got, "every body line is masked, none dropped")

	var out bytes.Buffer
	_, err := CopyMasked(&out, strings.NewReader(in))
	require.NoError(t, err)
	assert.Equal(t, got, out.String())

	// a BEGIN marker in prose does not swallow the following lines
	prose := "expected -----BEGIN RSA PRIVATE KEY-----\nlevel=info msg=next line\n"
	assert.Equal(t, prose, MaskText(prose))
}

func TestMaskTextChpasswdList(t *testing.T) {
	in := "#cloud-config\nchpasswd:\n  expire: false\n  list: |\n    root:" + lkPw + "\n    admin:" + lkTok + "\nruncmd:\n  - echo a:b\n"
	got := MaskText(in)
	assert.NotContains(t, got, lkPw)
	assert.NotContains(t, got, lkTok)
	assert.Contains(t, got, "root:***")
	assert.Contains(t, got, "  expire: false")
	assert.Contains(t, got, "echo a:b", "the chpasswd context ends with the block")
	// user:value outside a chpasswd context is not a password
	assert.Equal(t, "image: nginx:1.25 host: a:b", maskLine("image: nginx:1.25 host: a:b"))
}

func TestMaskLineFalsePositives(t *testing.T) {
	for _, s := range []string{
		"E1205 failed to refresh token: Unauthorized",
		"invalid password: too short",
		"error getting credentials: exit status 1",
		"token: expired",
		"Basic authentication is disabled",
		"X509v3 Basic Constraints: critical",
		"x509: basic constraints check failed",
		"Bearer authentication failed",
		"checksum/secret: " + strings.Repeat("ab12", 16),
		"image: registry.example.com/app@sha256:" + strings.Repeat("ab", 32),
		"uid: 0f8fad5b-d9cb-469f-a165-70867728950e",
		"nodeIP: 10.0.0.5 addr=10.0.0.6:6443",
		"secret: cattle-system/tls-rancher",
		"journalctl -u rke2-server",
		"docker run -u 1000:1000 img",
		"tar -pcf /tmp/x.tar /etc",
	} {
		assert.Equal(t, s, maskLine(s), s)
	}
	// the Basic/Bearer rule still masks real credentials
	assert.Equal(t, `Authorization: Basic ***`, maskLine("Authorization: Basic "+lkTok))
	assert.Equal(t, `-H "authorization: bearer ***"`, maskLine(`-H "authorization: bearer `+lkTok+`"`))
	assert.Equal(t, `token: ***`, maskLine("token: "+lkTok))
	assert.False(t, isSensitiveKey("checksum/secret"))
}

func TestRedactArgsNestedPairs(t *testing.T) {
	args := []interface{}{"create", "secret", "generic", "x", "--from-literal=password=" + lkPw, "--from-literal", "token=" + lkTok,
		"--env=NPM_TOKEN=" + lkTok, "--from-literal=username=admin"}
	redactArgs(args)
	for _, a := range args {
		assert.NotContains(t, a, lkPw)
		assert.NotContains(t, a, lkTok)
	}
	assert.Equal(t, "--from-literal=password=***", args[4])
	assert.Equal(t, "--from-literal=username=admin", args[8])
}

func TestRedactObjectPEMAndDockerAuth(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"c","annotations":{"checksum/secret":"` + strings.Repeat("ab12", 16) + `"}},
		"data":{"config.json":` + jsonQuote(`{"auths":{"r":{"auth":"`+lkTok+`"}}}`) + `,
		"app.yaml":` + jsonQuote("tls:\n  key: |\n    -----BEGIN EC PRIVATE KEY-----\n    "+lkKey+"\n    -----END EC PRIVATE KEY-----\n") + `}}]}`
	b, err := yamlMarshal(parseList(t, raw, "v1", "ConfigMap"))
	require.NoError(t, err)
	assert.NotContains(t, b, lkTok)
	assert.NotContains(t, b, lkKey)
	assert.Contains(t, b, strings.Repeat("ab12", 16), "checksum annotations are digests")
}

// Credentials the secret scan reports with high confidence are masked.
func TestMaskLineHighConfidenceShapes(t *testing.T) {
	rancherTok := "token-" + "zq9xk" + ":" + strings.Repeat("m4", 27)
	kcTok := "kubeconfig-" + "u-ab1cd2efg" + ":" + strings.Repeat("h7", 27)
	jwt := b64url(`{"alg":"RS256","kid":"x"}`) + "." + b64url(`{"sub":"system:serviceaccount:a:b"}`) + "." + strings.Repeat("Sg_9", 6)
	aws := "AK" + "IA" + "Z7XV2MNB4TPQ3EGR"
	cases := []struct{ in, want string }{
		{"rancher login " + rancherTok + " --server x", "rancher login token-zq9xk:*** --server x"},
		{"server: https://r  user: " + kcTok, "server: https://r  user: kubeconfig-u-ab1cd2efg:***"},
		{"mounted projected " + jwt + " ok", "mounted projected *** ok"},
		{"export AWS_ACCESS_KEY_ID=" + aws, "export AWS_ACCESS_KEY_ID=***"},
		{"keyid " + aws + ".", "keyid ***."},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, maskLine(c.in), c.in)
	}
	notJWT := "eyJ" + strings.Repeat("Q", 20) + ".eyJ" + strings.Repeat("R", 20) + "." + strings.Repeat("S", 20)
	for _, s := range []string{"see " + notJWT, "docs: AK" + "IA" + "IOSFODNN7EXAMPLE"} {
		assert.Equal(t, s, maskLine(s))
	}
}
