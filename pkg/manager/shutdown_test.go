package manager

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
	"github.com/rancher/support-bundle-kit/pkg/types"
)

const (
	tNS   = "sb-run-abc12"
	tRun  = "run-abc12"
	tRBAC = "sb-run-abc12"
)

func runObjects(nsLabels map[string]string, job *batchv1.Job) []runtime.Object {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "manager-x", Namespace: tNS,
			OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "manager", APIVersion: "batch/v1"}}},
		Spec: corev1.PodSpec{ServiceAccountName: tRBAC},
	}
	objs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tNS, Labels: nsLabels}},
		pod,
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: tRBAC}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: tRBAC}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
	}
	if job != nil {
		objs = append(objs, job)
	}
	return objs
}

var managedLabels = map[string]string{ManagedNamespaceLabel: "true", types.SupportBundleLabelKey: tRun}

func baseRun(done bool) selfCleanupRun {
	return selfCleanupRun{namespace: tNS, bundle: tRun, podName: "manager-x", done: done, now: time.Now()}
}

func exists(t *testing.T, cs *fake.Clientset) (ns, cr, crb bool) {
	t.Helper()
	ctx := context.Background()
	_, err := cs.CoreV1().Namespaces().Get(ctx, tNS, metav1.GetOptions{})
	ns = err == nil
	_, err = cs.RbacV1().ClusterRoles().Get(ctx, tRBAC, metav1.GetOptions{})
	cr = err == nil
	_, err = cs.RbacV1().ClusterRoleBindings().Get(ctx, tRBAC, metav1.GetOptions{})
	crb = err == nil
	return
}

func TestSelfCleanupDeletesLabelledRunWhenDone(t *testing.T) {
	cs := fake.NewClientset(runObjects(managedLabels, nil)...)
	deleted := selfCleanup(context.Background(), cs, baseRun(true))
	assert.Equal(t, []string{"namespace/" + tNS, "clusterrolebinding/" + tRBAC, "clusterrole/" + tRBAC}, deleted,
		"the namespace first: the ClusterRole is what authorises its deletion")
	ns, cr, crb := exists(t, cs)
	assert.False(t, ns || cr || crb)
	_, err := cs.RbacV1().ClusterRoles().Get(context.Background(), "other", metav1.GetOptions{})
	assert.NoError(t, err, "other ClusterRoles stay")
}

func TestSelfCleanupLeavesUnlabelledNamespaces(t *testing.T) {
	for name, labels := range map[string]map[string]string{
		"standalone (no label)": {types.SupportBundleLabelKey: tRun},
		"other run":             {ManagedNamespaceLabel: "true", types.SupportBundleLabelKey: "run-other"},
		"label not true":        {ManagedNamespaceLabel: "false", types.SupportBundleLabelKey: tRun},
	} {
		cs := fake.NewClientset(runObjects(labels, nil)...)
		assert.Empty(t, selfCleanup(context.Background(), cs, baseRun(true)), name)
		ns, cr, crb := exists(t, cs)
		assert.True(t, ns && cr && crb, name)
	}

	cs := fake.NewClientset(runObjects(managedLabels, nil)...)
	r := baseRun(true)
	r.harvester = true
	assert.Empty(t, selfCleanup(context.Background(), cs, r), "never for Harvester")

	r = baseRun(true)
	r.namespace = "cattle-system"
	cs = fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "cattle-system", Labels: managedLabels}})
	assert.Empty(t, selfCleanup(context.Background(), cs, r), "never cattle-system")
}

func TestSelfCleanupMidRunOnlyAfterDeadline(t *testing.T) {
	// stopped mid-run (drain, eviction): keep everything so the Job retries
	cs := fake.NewClientset(runObjects(managedLabels, nil)...)
	assert.Empty(t, selfCleanup(context.Background(), cs, baseRun(false)))
	ns, cr, crb := exists(t, cs)
	assert.True(t, ns && cr && crb)

	deadline := int64(600)
	job := func(start time.Time, conds ...batchv1.JobCondition) *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "manager", Namespace: tNS},
			Spec:   batchv1.JobSpec{ActiveDeadlineSeconds: &deadline},
			Status: batchv1.JobStatus{StartTime: &metav1.Time{Time: start}, Conditions: conds}}
	}
	// deadline not reached
	cs = fake.NewClientset(runObjects(managedLabels, job(time.Now().Add(-time.Minute)))...)
	assert.Empty(t, selfCleanup(context.Background(), cs, baseRun(false)))
	// within the grace period of the deadline
	cs = fake.NewClientset(runObjects(managedLabels, job(time.Now().Add(-590*time.Second)))...)
	assert.Len(t, selfCleanup(context.Background(), cs, baseRun(false)), 3)
	// DeadlineExceeded condition
	cs = fake.NewClientset(runObjects(managedLabels, job(time.Now(),
		batchv1.JobCondition{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: batchv1.JobReasonDeadlineExceeded}))...)
	assert.Len(t, selfCleanup(context.Background(), cs, baseRun(false)), 3)
}

func TestSelfCleanupForbiddenAndNotFoundAreSuccess(t *testing.T) {
	cs := fake.NewClientset(runObjects(managedLabels, nil)...)
	cs.PrependReactor("delete", "clusterroles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "clusterroles"}, tRBAC, nil)
	})
	require.NoError(t, cs.RbacV1().ClusterRoleBindings().Delete(context.Background(), tRBAC, metav1.DeleteOptions{}))
	var calls []string
	cs.PrependReactor("delete", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		calls = append(calls, a.GetResource().Resource)
		return false, nil, nil
	})
	deleted := selfCleanup(context.Background(), cs, baseRun(true))
	assert.Equal(t, []string{"namespace/" + tNS}, deleted)
	assert.Equal(t, []string{"namespaces", "clusterrolebindings", "clusterroles"}, calls, "a 403 or 404 does not stop the next deletion")
}

// afterStop only touches the cluster with --self-cleanup.
func TestAfterStopSelfCleanupOnlyWhenEnabled(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	k8s, err := client.NewKubernetesClient(context.Background(), &rest.Config{Host: srv.URL})
	require.NoError(t, err)

	m := &SupportBundleManager{k8s: k8s, PodNamespace: tNS, BundleName: tRun}
	m.markDone()
	assert.NoError(t, m.afterStop())
	mu.Lock()
	assert.Empty(t, requests, "no API call without --self-cleanup")
	mu.Unlock()

	m.SelfCleanup = true
	assert.NoError(t, m.afterStop())
	mu.Lock()
	assert.Contains(t, requests, "GET /api/v1/namespaces/"+tNS, "the run namespace is checked")
	mu.Unlock()
}

func TestAfterStopExitCode(t *testing.T) {
	m := &SupportBundleManager{}
	assert.ErrorIs(t, m.afterStop(), ErrInterrupted, "stopped before the bundle was ready: the Job retries")
	m.markDone()
	assert.NoError(t, m.afterStop(), "stopped after the bundle was ready")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m = &SupportBundleManager{context: ctx}
	m.markDone()
	assert.ErrorIs(t, m.afterStop(), ErrInterrupted, "phase done reached after the signal does not count")
}

// The cleanup fits in a short pod grace period (5s).
func TestSelfCleanupTimeoutFitsGracePeriod(t *testing.T) {
	assert.LessOrEqual(t, selfCleanupTimeout, 4*time.Second)
	five, one := int64(5), int64(1)
	assert.Equal(t, 4*time.Second, cleanupBudget(&corev1.Pod{Spec: corev1.PodSpec{TerminationGracePeriodSeconds: &five}}))
	assert.Equal(t, 500*time.Millisecond, cleanupBudget(&corev1.Pod{Spec: corev1.PodSpec{TerminationGracePeriodSeconds: &one}}))
	assert.Equal(t, selfCleanupTimeout, cleanupBudget(nil))
}

// By default a run that cannot start waits for the stop signal and exits 0,
// as it always did.
func TestRunWaitsAfterInitFailureByDefault(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := &SupportBundleManager{context: ctx}
	done := make(chan error, 1)
	go func() { done <- m.Run() }()
	select {
	case <-done:
		t.Fatal("Run returned before it was stopped")
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the stop")
	}
}

func TestRunExitsWhenInitFailsWithStrictExit(t *testing.T) {
	// no namespace: check() fails before anything starts. The test brings
	// its own context: the process signal context can be set up only once,
	// so Run would panic under -count > 1.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &SupportBundleManager{context: ctx, StrictExit: true}
	done := make(chan error, 1)
	go func() { done <- m.Run() }()
	select {
	case err := <-done:
		assert.Error(t, err, "the process must exit non-zero so the Job fails visibly")
	case <-time.After(10 * time.Second):
		t.Fatal("Run kept idling after an init failure")
	}
}

// With --strict-exit, a stop signal during a long phase ends Run at once
// (exit 143 and self-cleanup) instead of waiting for the phase until SIGKILL.
func TestRunStopsDuringAPhase(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := &SupportBundleManager{context: ctx}
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	err := m.runUntilStopped(func() { time.Sleep(10 * time.Second) })
	assert.ErrorIs(t, err, ErrInterrupted)
	assert.Less(t, time.Since(start), 2*time.Second)

	// phases that finish: wait for the signal, then exit 0 when done
	ctx, cancel = context.WithCancel(context.Background())
	m = &SupportBundleManager{context: ctx}
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	assert.NoError(t, m.runUntilStopped(m.markDone))
}

func TestWaitNodesStopsOnSignal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := &SupportBundleManager{context: ctx, ch: make(chan struct{}), expectedNodes: map[string]string{"a": "a"}, NodeTimeout: time.Hour}
	m.checkPendingNodes = func([]string) map[string]string { return nil }
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	m.waitNodesCompleted()
	assert.Less(t, time.Since(start), 2*time.Second)
}
