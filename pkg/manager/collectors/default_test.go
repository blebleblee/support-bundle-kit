package collectors

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The built-in namespaces are upstream's; callers add more with --namespaces.
func TestDefaultNamespaces(t *testing.T) {
	assert.Equal(t, []string{"default", "kube-system", "cattle-system"}, DefaultNamespaces)
}

func TestNewDefaultModule(t *testing.T) {
	customNS := []string{"app-ns-1", "app-ns-2"}
	mod := NewDefaultModule(nil, "Default", customNS)

	assert.NotNil(t, mod)
	assert.Equal(t, "Default", mod.name)
	assert.Equal(t, customNS, mod.nameSpaces)
}
