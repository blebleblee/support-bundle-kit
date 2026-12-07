package client

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
)

func TestTolerateGroupDiscoveryFailure(t *testing.T) {
	lists := []*metav1.APIResourceList{{GroupVersion: "v1"}}

	t.Run("no error", func(t *testing.T) {
		got, err := tolerateGroupDiscoveryFailure(lists, nil)(nil)
		assert.NoError(t, err)
		assert.Equal(t, lists, got)
	})

	t.Run("partial group failure keeps the available lists", func(t *testing.T) {
		partial := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
			{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("the server is currently unable to handle the request"),
		}}
		var errLog bytes.Buffer
		got, err := tolerateGroupDiscoveryFailure(lists, partial)(&errLog)
		assert.NoError(t, err)
		assert.Equal(t, lists, got)
		assert.Contains(t, errLog.String(), "metrics.k8s.io")
	})

	t.Run("other errors are returned", func(t *testing.T) {
		got, err := tolerateGroupDiscoveryFailure(lists, errors.New("connection refused"))(nil)
		assert.Error(t, err)
		assert.Nil(t, got)
	})
}

func TestPreferredResourcesAreCachedAndListableOnly(t *testing.T) {
	calls := 0
	dc := &DiscoveryClient{fetchPreferred: func() ([]*metav1.APIResourceList, error) {
		calls++
		return []*metav1.APIResourceList{
			{GroupVersion: "v1", APIResources: []metav1.APIResource{
				{Name: "pods", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch"}},
				{Name: "bindings", Namespaced: true, Verbs: metav1.Verbs{"create"}},
			}},
			{GroupVersion: "authentication.k8s.io/v1", APIResources: []metav1.APIResource{
				{Name: "tokenreviews", Verbs: metav1.Verbs{"create"}},
			}},
			{GroupVersion: "authorization.k8s.io/v1", APIResources: []metav1.APIResource{
				{Name: "subjectaccessreviews", Verbs: metav1.Verbs{"create"}},
				{Name: "localsubjectaccessreviews", Namespaced: true, Verbs: metav1.Verbs{"create"}},
				{Name: "selfsubjectaccessreviews", Verbs: metav1.Verbs{"create"}},
			}},
		}, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
			{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("unavailable"),
		}}
	}}

	var errLog bytes.Buffer
	for i := 0; i < 5; i++ { // e.g. one call per namespace
		lists, err := dc.preferredResources(&errLog)
		assert.NoError(t, err)
		var names []string
		for _, l := range lists {
			for _, r := range l.APIResources {
				names = append(names, r.Name)
			}
		}
		assert.Equal(t, []string{"pods"}, names)
	}
	assert.Equal(t, 1, calls, "discovery runs once per collection")
	assert.Equal(t, 1, bytes.Count(errLog.Bytes(), []byte("Partial API discovery failure")), "partial failure logged once")
}

func TestPreferredResourcesHardFailureIsRetried(t *testing.T) {
	calls := 0
	dc := &DiscoveryClient{fetchPreferred: func() ([]*metav1.APIResourceList, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("connection refused")
		}
		return []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Namespaced: true, Verbs: metav1.Verbs{"list"}}}}}, nil
	}}
	_, err := dc.preferredResources(nil)
	assert.Error(t, err)
	lists, err := dc.preferredResources(nil)
	assert.NoError(t, err)
	assert.Len(t, lists[0].APIResources, 1)
	assert.Equal(t, 2, calls)
}
