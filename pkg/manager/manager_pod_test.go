package manager

import (
	"fmt"
	"testing"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakePodGetter struct {
	byName   map[string]*corev1.Pod
	byLabels []corev1.Pod
	listErr  error
	gets     []string
}

func (f *fakePodGetter) GetPodBy(_, name string) (*corev1.Pod, error) {
	f.gets = append(f.gets, name)
	if p, ok := f.byName[name]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("pods %q not found", name)
}

func (f *fakePodGetter) GetPodsListByLabels(_, _ string) (*corev1.PodList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &corev1.PodList{Items: f.byLabels}, nil
}

func mgrPod(name string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func TestFindManagerPodByDownwardAPIName(t *testing.T) {
	f := &fakePodGetter{byName: map[string]*corev1.Pod{"mgr-abc": mgrPod("mgr-abc")}}
	p, err := findManagerPod(f, "run-ns", "b", "mgr-abc", "")
	require.NoError(t, err)
	assert.Equal(t, "mgr-abc", p.Name)
}

func TestFindManagerPodFallsBackToLabelsThenHostname(t *testing.T) {
	// POD_NAME unset, labelled pod present (Rancher/Harvester controllers)
	f := &fakePodGetter{byLabels: []corev1.Pod{*mgrPod("labelled")}}
	p, err := findManagerPod(f, "ns", "b", "", "")
	require.NoError(t, err)
	assert.Equal(t, "labelled", p.Name)

	// no labels (the old standalone manifest): the host name is the pod name
	f = &fakePodGetter{byName: map[string]*corev1.Pod{"host-pod": mgrPod("host-pod")}}
	p, err = findManagerPod(f, "ns", "b", "", "host-pod")
	require.NoError(t, err)
	assert.Equal(t, "host-pod", p.Name)
}

func TestFindManagerPodErrorNamesTheFix(t *testing.T) {
	f := &fakePodGetter{listErr: errors.New("forbidden")}
	_, err := findManagerPod(f, "ns", "b", "gone", "other")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "POD_NAME")
	assert.Contains(t, err.Error(), "forbidden")

	f = &fakePodGetter{byLabels: []corev1.Pod{*mgrPod("a"), *mgrPod("b")}}
	_, err = findManagerPod(f, "ns", "b", "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "2 pods")
}
