package collectors

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Values that are not credentials and were masked in a normal bundle.
func TestRedactKeepsNonCredentialValues(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"ns1","annotations":{
		"management.cattle.io/no-default-sa-token":"true",
		"example.com/token-count":"3",
		"example.com/secret":"false",
		"example.com/api-token":"` + lkTok + `"}}}]}`
	item := firstItem(t, parseList(t, raw, "v1", "Namespace"))
	ann := item["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Equal(t, "true", ann["management.cattle.io/no-default-sa-token"])
	assert.Equal(t, "3", ann["example.com/token-count"])
	assert.Equal(t, "false", ann["example.com/secret"])
	assert.Equal(t, RedactedValue, ann["example.com/api-token"])
	assert.Equal(t, RedactedValue, redactString("password", "123456"), "longer numbers can be PINs")
}

func TestRedactArgsHelmSetOnlySensitiveKeys(t *testing.T) {
	args := []interface{}{"upgrade", "--set", "global.systemDefaultRegistry=,replicas=3,auth.password=" + lkPw,
		"--set-string=image.tag=v1,adminPassword=" + lkPw + ",repo=https://u:" + lkPw + "@git.example.com",
		"--dynamic-serving-ca-secret-name=serving-ca", "--client-secret-name", "oidc-client"}
	redactArgs(args)
	assert.Equal(t, "global.systemDefaultRegistry=,replicas=3,auth.password=***", args[2])
	assert.Equal(t, "--set-string=image.tag=v1,adminPassword=***,repo=https://***:***@git.example.com", args[3])
	assert.Equal(t, "--dynamic-serving-ca-secret-name=serving-ca", args[4], "secret names are references")
	assert.Equal(t, "oidc-client", args[6])
	assert.Equal(t, "--client-ca-secret-name=x --secretRef=y", maskLine("--client-ca-secret-name=x --secretRef=y"))
}

func TestRedactKeepsNodeDriverFieldAnnotations(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"harvester","annotations":{
		"passwordFields":"password,apiKey",
		"privateCredentialFields":"kubeconfigContent,password",
		"file-to-field-aliases":"sshKey:sshKeyContents,kubeconfig:kubeconfigContent",
		"ui-field-hints":"{\"password\":{\"type\":\"password\"},\"sshKeyContents\":{\"type\":\"multiline\"}}"}}}]}`
	item := firstItem(t, parseList(t, raw, "management.cattle.io/v3", "NodeDriver"))
	ann := item["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Equal(t, "password,apiKey", ann["passwordFields"])
	assert.Equal(t, "kubeconfigContent,password", ann["privateCredentialFields"])
	assert.Equal(t, "sshKey:sshKeyContents,kubeconfig:kubeconfigContent", ann["file-to-field-aliases"])
	assert.Equal(t, `{"password":{"type":"password"},"sshKeyContents":{"type":"multiline"}}`, ann["ui-field-hints"])
	// a JSON object value is structure, not a credential
	assert.Equal(t, `{"password":{"type":"x"}}`, maskLine(`{"password":{"type":"x"}}`))
	require.NotEqual(t, `{"password":"x1"}`, maskLine(`{"password":"x1"}`))
}
