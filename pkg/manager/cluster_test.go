package manager

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// By default only core Secrets are excluded, as always.
func TestDefaultExcludeResourcesOnlySecrets(t *testing.T) {
	m := &SupportBundleManager{}
	m.setCollectionDefaults()
	c := &Cluster{sbm: m}

	for _, e := range []struct{ gv, resource string }{
		{"v1", "secrets"},
	} {
		gv, err := schema.ParseGroupVersion(e.gv)
		require.NoError(t, err)
		assert.True(t, c.matchesExcludeResources(gv, metav1.APIResource{Name: e.resource}), "%s %s", e.gv, e.resource)
	}
	for _, k := range []struct{ gv, resource string }{
		{"v1", "configmaps"},
		{"v1", "events"},
		{"events.k8s.io/v1", "events"},
		{"management.cattle.io/v3", "tokens"},
		{"management.cattle.io/v3", "authconfigs"},
		{"fleet.cattle.io/v1alpha1", "contents"},
	} {
		gv, err := schema.ParseGroupVersion(k.gv)
		require.NoError(t, err)
		assert.False(t, c.matchesExcludeResources(gv, metav1.APIResource{Name: k.resource}), "%s %s", k.gv, k.resource)
	}

	// --exclude-resources still adds to them
	m = &SupportBundleManager{ExcludeResourceList: []string{"events.events.k8s.io"}}
	m.setCollectionDefaults()
	gv, _ := schema.ParseGroupVersion("events.k8s.io/v1")
	assert.True(t, (&Cluster{sbm: m}).matchesExcludeResources(gv, metav1.APIResource{Name: "events"}))
}

func TestExcludeRancherCredentials(t *testing.T) {
	m := &SupportBundleManager{ExcludeRancherCredentials: true}
	m.setCollectionDefaults()
	c := &Cluster{sbm: m}

	excluded := []struct{ gv, resource string }{
		{"v1", "secrets"},
		{"management.cattle.io/v3", "tokens"},
		{"management.cattle.io/v3", "clusterregistrationtokens"},
		{"management.cattle.io/v3", "samltokens"},
		{"management.cattle.io/v3", "authconfigs"},
		{"management.cattle.io/v3", "userattributes"},
		{"management.cattle.io/v3", "preferences"},
		{"management.cattle.io/v3", "oidcclients"},
		{"fleet.cattle.io/v1alpha1", "clusterregistrationtokens"},
		{"ext.cattle.io/v1", "passwordchangerequests"},
		{"fleet.cattle.io/v1alpha1", "contents"},
		{"ext.cattle.io/v1", "tokens"},
		{"ext.cattle.io/v1", "kubeconfigs"},
		{"ext.cattle.io/v1", "cloudcredentials"},
	}
	for _, e := range excluded {
		gv, err := schema.ParseGroupVersion(e.gv)
		require.NoError(t, err)
		assert.True(t, c.matchesExcludeResources(gv, metav1.APIResource{Name: e.resource}), "%s %s", e.gv, e.resource)
	}

	kept := []struct{ gv, resource string }{
		{"v1", "configmaps"},
		{"v1", "events"},
		{"events.k8s.io/v1", "events"},
		{"management.cattle.io/v3", "clusters"},
		{"management.cattle.io/v3", "settings"},
		{"fleet.cattle.io/v1alpha1", "bundles"},
		{"provisioning.cattle.io/v1", "clusters"},
	}
	for _, k := range kept {
		gv, err := schema.ParseGroupVersion(k.gv)
		require.NoError(t, err)
		assert.False(t, c.matchesExcludeResources(gv, metav1.APIResource{Name: k.resource}), "%s %s", k.gv, k.resource)
	}
}
