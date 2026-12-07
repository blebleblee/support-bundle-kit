package collectors

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The credential keys are defined for cluster objects (keyClass), for text
// lines (maskLine) and for node files (hack/sbk-redact-lib.sh, see
// key_sync_node_test.go). Every key of the shared corpus must be a credential
// key for all of them, and the plain keys for none, so a key added to one
// list is added to the others.
var (
	sharedCredentialKeys = []string{
		"password", "passwd", "token", "secret", "client_secret", "client-secret", "clientSecret",
		"api_key", "api-key", "apikey", "access_key", "accessKey", "private_key", "privateKey",
		"secret_key", "secretKey", "passphrase", "auth", "db_password", "agent-token",
	}
	sharedPlainKeys = []string{"username", "user", "server", "endpoint", "region", "image", "address", "name"}
)

const keySyncValue = "Zq8vX3kP9mW2rT7y"

func TestCredentialKeysAgreeBetweenObjectsAndLines(t *testing.T) {
	for _, k := range sharedCredentialKeys {
		assert.True(t, isSensitiveKey(k), "keyClass: %s", k)
		assert.NotContains(t, maskLine(k+": "+keySyncValue), keySyncValue, "maskLine: %s", k)
	}
	for _, k := range sharedPlainKeys {
		assert.False(t, isSensitiveKey(k), "keyClass: %s", k)
		assert.Contains(t, maskLine(k+": "+keySyncValue), keySyncValue, "maskLine: %s", k)
	}
}
