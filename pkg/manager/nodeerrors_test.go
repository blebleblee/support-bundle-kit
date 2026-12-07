package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/rancher/support-bundle-kit/pkg/types"
)

func TestNodeErrorsAreRecordedInBundleAndStatus(t *testing.T) {
	m := &SupportBundleManager{OutputDir: t.TempDir()}
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))
	m.recordNodeError("Node collection failed, the bundle has no node data: %v\n", errors.New("no manager pod"))

	b, err := os.ReadFile(filepath.Join(m.getWorkingDir(), "bundleGenerationError.log"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "no manager pod")

	m.status.RLock()
	out, err := json.Marshal(m.status.ManagerStatus)
	m.status.RUnlock()
	require.NoError(t, err)
	assert.Contains(t, string(out), `"NodeErrors":["Node collection failed, the bundle has no node data: no manager pod"]`)
}

func TestStatusJSONUnchangedWithoutNodeErrors(t *testing.T) {
	out, err := json.Marshal(types.ManagerStatus{})
	require.NoError(t, err)
	assert.NotContains(t, string(out), "NodeErrors")
}

func TestNodeErrorsAreCapped(t *testing.T) {
	var s ManagerStatus
	for i := 0; i < types.MaxStatusNodeErrors+5; i++ {
		s.AddNodeError(fmt.Sprintf("node %d", i))
	}
	require.Len(t, s.NodeErrors, types.MaxStatusNodeErrors)
	assert.Equal(t, "node 0", s.NodeErrors[0])
	assert.Equal(t, "... and 6 more, see bundleGenerationError.log", s.NodeErrors[types.MaxStatusNodeErrors-1])
}

func TestNoAgentPodsMessageNamesFailedCreate(t *testing.T) {
	now := time.Now()
	events := &corev1.EventList{Items: []corev1.Event{
		{Reason: "FailedCreate", Message: "old", LastTimestamp: metav1.NewTime(now.Add(-time.Minute))},
		{Reason: "FailedCreate", Message: `pods "a" is forbidden: violates PodSecurity "restricted:latest": host namespaces (hostPID=true)`, LastTimestamp: metav1.NewTime(now)},
		{Reason: "SuccessfulDelete", Message: "x", LastTimestamp: metav1.NewTime(now.Add(time.Minute))},
	}}
	msg, failed := noAgentPodsMessage(events, nil, 3)
	assert.True(t, failed)
	assert.Contains(t, msg, "FailedCreate")
	assert.Contains(t, msg, "violates PodSecurity")

	msg, failed = noAgentPodsMessage(nil, errors.New("events is forbidden"), 3)
	assert.False(t, failed)
	assert.Equal(t, "agent DaemonSet created no pods (its events are not readable: events is forbidden)", msg)

	msg, failed = noAgentPodsMessage(&corev1.EventList{}, nil, 0)
	assert.False(t, failed)
	assert.Contains(t, msg, "no node matches")
}
