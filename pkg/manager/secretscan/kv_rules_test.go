package secretscan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	awsSecret = "wJal" + rep("rXUt", 9)
	plainPw   = "Hunt" + "er2" + "Pw!x"
	rancherKC = "kubeconfig-" + "u-ab1cd2efg" + ":" + rep("h7", 27)
	urlTok    = "x7" + rep("kq9z", 12)
	urlSig    = "a1B2" + rep("c3D4", 8)
)

func TestKeyValueAndURLRules(t *testing.T) {
	cases := []struct {
		name, line, kind string
	}{
		{"env-style AWS secret", "export AWS_SECRET_ACCESS_KEY=" + awsSecret, KindAWSSecretKey},
		{"YAML secretAccessKey", "  secretAccessKey: " + awsSecret, KindAWSSecretKey},
		{"password=", "connecting with password=" + plainPw, KindKeyValue},
		{"JSON password", `{"user":"a","password":"` + plainPw + `"}`, KindKeyValue},
		{"api_key", "api_key: " + plainPw, KindKeyValue},
		{"basic auth URL", "remote https://deploy:" + plainPw + "@git.example.com/r.git", KindURLPassword},
		{"Rancher kubeconfig token", "    token: " + rancherKC, KindRancherToken},
		{"Rancher import URL", "curl -sfL https://r.example.com/v3/import/" + urlTok + "_c-m-abc12.yaml | sh", KindURLToken},
		{"Elemental registration URL", "url: https://r.example.com/elemental/registration/" + urlTok, KindURLToken},
		{"SAS sig", "https://a.blob.core.windows.net/c/b?sv=2020-08-04&sig=" + urlSig + "&se=x", KindURLToken},
		{"S3 presigned signature", "https://b.s3.amazonaws.com/k?X-Amz-Date=1&X-Amz-Signature=" + urlSig, KindURLToken},
		{"S3 presigned credential", "https://b.s3.amazonaws.com/k?X-Amz-Credential=" + urlSig + "&X-Amz-Date=1", KindURLToken},
		{"S3 session token", "https://b.s3.amazonaws.com/k?X-Amz-Security-Token=" + urlSig, KindURLToken},
		{"access_token param", "https://h/cb?state=1&access_token=" + urlSig, KindURLToken},
		{"redacted in brackets", "password: [REDACTED]", ""},
		{"JSON-escaped redacted", `{"token":"\u003credacted\u003e"}`, ""},
		{"redacted marker", "token=REDACTED_TOKEN_1", ""},
		{"masked inside", "token: ab***cdefgh12", ""},
		{"masked import URL", "https://r.example.com/v3/import/***_c-m-abc12.yaml", ""},
		{"masked signature", "https://h/k?X-Amz-Signature=***", ""},

		{"masked", "password=***", ""},
		{"masked URL", "https://***:***@git.example.com", ""},
		{"variable", "password=${DB_PASSWORD}", ""},
		{"command substitution", "password=$(cat /run/secrets/pw)", ""},
		{"placeholder", "password: <your-password>", ""},
		{"changeme", "password=changeme", ""},
		{"word", "token: refreshing", ""},
		{"reference", "secret: my-secret-name", ""},
		{"namespaced reference", "credentialSecret: cattle-global-data:cc-abcde", ""},
		{"path", "token: /var/run/secrets/kubernetes.io/serviceaccount/token", ""},
		{"short", "password=abc1", ""},
		{"secretName key", "secretName: tls-rancher-ingress-2", ""},
		{"tokenTTL", "tokenTTL: 3600", ""},
		{"URL without password", "ssh://git@github.com/org/repo.git", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "yamls/x.yaml", c.line+"\n")
			res, err := Scan(root, DefaultOptions)
			require.NoError(t, err)
			if c.kind == "" {
				assert.Empty(t, res.Findings)
				return
			}
			require.Len(t, res.Findings, 1, "%+v", res.Findings)
			assert.Equal(t, c.kind, res.Findings[0].Kind)
		})
	}
}
