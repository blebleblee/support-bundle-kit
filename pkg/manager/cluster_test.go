package manager

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"

	"context"
	"sync"
	"time"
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

func TestPodContainerNamesIncludesInitContainers(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "init"}},
			Containers:     []corev1.Container{{Name: "main"}, {Name: "sidecar"}},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "init", RestartCount: 2}},
			ContainerStatuses:     []corev1.ContainerStatus{{Name: "main", RestartCount: 0}, {Name: "sidecar", RestartCount: 5}},
		},
	}
	assert.Equal(t, []string{"init", "main", "sidecar"}, podContainerNames(pod, true))
	assert.Equal(t, []string{"main", "sidecar"}, podContainerNames(pod, false), "init containers only with --init-container-logs")
}

func TestPreviousLogsOnlyForTerminatedInstances(t *testing.T) {
	terminated := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
	pod := &corev1.Pod{
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "init-restarted", RestartCount: 1, LastTerminationState: terminated},
				{Name: "init-ok"},
			},
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "restarted", RestartCount: 3, LastTerminationState: terminated},
				// helm-install-traefik: restarted, but the old container was removed
				{Name: "helm", RestartCount: 1},
				{Name: "fresh"},
			},
		},
	}
	assert.Equal(t, map[string]bool{"init-restarted": true, "restarted": true}, containersWithPreviousLog(pod))

	gone := fmt.Errorf(`previous terminated container "helm" in pod "helm-install-traefik-x" not found`)
	assert.True(t, previousLogGone(gone))
	assert.False(t, previousLogGone(fmt.Errorf("dial tcp 10.0.0.1:10250: i/o timeout")))
}

func TestContainerLogsMaskedOnlyWithRedact(t *testing.T) {
	pw := "Pw" + "9x" + "Hunter"
	in := "2026-12-01T10:00:00Z starting with DB_PASSWORD=" + pw + "\n2026-12-01T10:00:01Z ready\n"
	for _, redact := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "ns", "pod", "c.log")
		var errLog bytes.Buffer
		streamLogToFile(io.NopCloser(strings.NewReader(in)), path, &errLog, redact)
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		if redact {
			assert.Equal(t, "2026-12-01T10:00:00Z starting with DB_PASSWORD=***\n2026-12-01T10:00:01Z ready\n", string(b))
		} else {
			assert.Equal(t, in, string(b), "without --redact the log is copied as it is")
		}
		assert.Empty(t, errLog.String())
	}
}

func TestPodLogJobsSkipUnreadyAndUnscheduledPods(t *testing.T) {
	pods := []corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "ok", Namespace: "ns"}, Spec: corev1.PodSpec{NodeName: "n1",
			InitContainers: []corev1.Container{{Name: "init"}}, Containers: []corev1.Container{{Name: "c"}}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "c", RestartCount: 2,
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "dead-node", Namespace: "ns"}, Spec: corev1.PodSpec{NodeName: "n2",
			Containers: []corev1.Container{{Name: "c"}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "pending", Namespace: "ns"}, Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "c"}}}},
	}
	ready := readyNodeNames([]corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "n2"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}}},
	})
	var errLog bytes.Buffer
	jobs := podLogJobs(pods, ready, "/logs", &errLog, true)
	require.Len(t, jobs, 3, "init + current + previous of the restarted container")
	for _, j := range jobs {
		assert.Equal(t, "ok", j.pod)
	}
	assert.True(t, jobs[2].previous)
	assert.Contains(t, errLog.String(), "ns/dead-node: node n2 is not Ready")
	assert.NotContains(t, errLog.String(), "pending")

	// unknown readiness (nodes not listable): nothing is skipped
	assert.Len(t, podLogJobs(pods[:2], nil, "/logs", &errLog, true), 4)
	// without --init-container-logs
	assert.Len(t, podLogJobs(pods[:2], nil, "/logs", &errLog, false), 3)
}

func TestRunPodLogJobsStopsAtDeadlineAndKeepsCollected(t *testing.T) {
	jobs := make([]podLogJob, 20)
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	fetched := 0
	var errLog bytes.Buffer
	runPodLogJobs(ctx, jobs, 4, func(ctx context.Context, j podLogJob) {
		mu.Lock()
		fetched++
		if fetched == 5 {
			cancel() // the phase deadline passes
		}
		mu.Unlock()
	}, &syncWriter{w: &errLog})
	cancel()
	assert.GreaterOrEqual(t, fetched, 5)
	assert.Less(t, fetched, 20)
	assert.Contains(t, errLog.String(), "Pod log time limit reached")
}

func TestRunPodLogJobsUsesAPool(t *testing.T) {
	const workers = 4
	var mu sync.Mutex
	running, peak := 0, 0
	full := make(chan struct{})
	runPodLogJobs(context.Background(), make([]podLogJob, 16), workers, func(ctx context.Context, j podLogJob) {
		mu.Lock()
		running++
		if running > peak {
			peak = running
		}
		if running == workers {
			select {
			case <-full:
			default:
				close(full)
			}
		}
		mu.Unlock()
		// the first jobs wait until the pool is full, so the peak does not
		// depend on how the scheduler interleaves them
		select {
		case <-full:
		case <-time.After(10 * time.Second):
		}
		mu.Lock()
		running--
		mu.Unlock()
	}, &bytes.Buffer{})
	assert.Equal(t, workers, peak)
}
