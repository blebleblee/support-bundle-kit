package secretscan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Log lines as they appear in pod logs (logs/<ns>/<pod>/<c>.log) and node
// logs (nodes/<node>.zip): each credential shape is reported exactly once,
// benign lines are not reported.
func TestLogLineCorpus(t *testing.T) {
	ts := "2026-12-01T10:00:00.000000000Z "
	cases := []struct {
		name string
		line string
		kind string // "" = must not be reported
	}{
		{"bearer header in request dump", ts + `level=debug msg="GET /v3" headers="Authorization: Bearer ` + bearerTok + `"`, KindBearer},
		{"JWT in bearer header is one finding", ts + `Authorization: Bearer ` + jwt, KindJWT},
		{"JWT in JSON", ts + `{"msg":"login","id_token":"` + jwt + `"}`, KindJWT},
		{"GitHub token in clone URL", ts + "cloning https://x-access-token:" + ghToken + "@github.com/org/repo", KindGitHubToken},
		{"AWS key in error", ts + "InvalidAccessKeyId: " + awsKey + " does not exist", KindAWSAccessKey},
		{"Slack token", ts + "posting with " + slackTok, KindSlackToken},
		{"Rancher API token", ts + "using token " + rancherTok, KindRancherToken},
		{"private key dumped", ts + pemKey, KindPrivateKey},

		{"AWS documentation key", ts + "example key " + awsExample, ""},
		{"base64 not a JWT", ts + "payload " + notJWT, ""},
		{"bearer word without value", ts + "Authorization header missing Bearer prefix", ""},
		{"short bearer", ts + "Authorization: Bearer abc", ""},
		{"token word", ts + "token-bucket refill rate=10 burst=20 token expired, refreshing", ""},
		{"github word", ts + "fetching ghcr.io/org/image:ghp-tag", ""},
		{"certificate", ts + "-----BEGIN CERTIFICATE-----", ""},
		{"public key", ts + "-----BEGIN PUBLIC KEY-----", ""},
		{"image digest", ts + "pulled docker.io/rancher/rancher@sha256:" + rep("0f", 32), ""},
		{"uuid", ts + "volume pvc-0f8fad5b-d9cb-469f-a165-70867728950e attached", ""},
		{"token key outside nodes is a key/value finding", ts + "token: " + kubeKey, KindKeyValue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "logs/ns/pod/app.log", "first line\n"+c.line+"\nlast line\n")
			res, err := Scan(root, DefaultOptions)
			require.NoError(t, err)
			if c.kind == "" {
				assert.Empty(t, res.Findings)
				return
			}
			require.Len(t, res.Findings, 1, "%+v", res.Findings)
			assert.Equal(t, c.kind, res.Findings[0].Kind)
			assert.Equal(t, 2, res.Findings[0].Line)
		})
	}
}

// Node files: kubeconfig credentials are reported only there, also inside
// the node zip, and masked values are not.
func TestNodeKubeconfigCorpus(t *testing.T) {
	root := t.TempDir()
	writeZip(t, root+"/nodes/node-a.zip", map[string]string{
		"node-a/configs/kubelet.kubeconfig": "users:\n- user:\n    client-key-data: " + kubeKey + "\n",
		"node-a/configs/masked.yaml":        "users:\n- user:\n    token: '***'\n    client-key-data: \"***\"\n",
		"node-a/logs/kubelet.log":           "I1201 flags: --token=" + "***" + "\n",
	})
	res, err := Scan(root, DefaultOptions)
	require.NoError(t, err)
	require.Len(t, res.Findings, 1, "%+v", res.Findings)
	assert.Equal(t, KindKubeconfigCred, res.Findings[0].Kind)
	assert.Contains(t, res.Findings[0].File, "kubelet.kubeconfig")
}
