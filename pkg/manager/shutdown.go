package manager

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/sirupsen/logrus"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/rancher/support-bundle-kit/pkg/types"
)

// ErrInterrupted is returned by Run with --strict-exit when the manager is
// stopped (SIGTERM, SIGINT) before the bundle is ready. The process then
// exits with InterruptedExitCode, so a Job counts the pod as failed and
// retries it instead of completing without a bundle.
var ErrInterrupted = errors.New("stopped by a signal before the bundle was ready")

// InterruptedExitCode is 128+SIGTERM, what a shell reports for a TERM kill.
const InterruptedExitCode = 143

// ManagedNamespaceLabel marks a namespace that a caller created for one run
// only. With --self-cleanup, only such a namespace (also labelled with this
// run's bundle name) is removed by selfCleanup.
const ManagedNamespaceLabel = "support-bundle-extension.cattle.io/managed"

// selfCleanupTimeout bounds the whole self-cleanup; it must fit in the pod's
// termination grace period. cleanupBudget shortens it further for a shorter
// grace period.
var selfCleanupTimeout = 4 * time.Second

// cleanupBudget is the time the deletions may take: one second less than the
// pod's grace period, at least 500ms, at most selfCleanupTimeout.
func cleanupBudget(pod *corev1.Pod) time.Duration {
	if pod == nil || pod.Spec.TerminationGracePeriodSeconds == nil {
		return selfCleanupTimeout
	}
	d := time.Duration(*pod.Spec.TerminationGracePeriodSeconds)*time.Second - time.Second
	if d < 500*time.Millisecond {
		d = 500 * time.Millisecond
	}
	if d > selfCleanupTimeout {
		d = selfCleanupTimeout
	}
	return d
}

// protectedNamespaces are never removed, whatever their labels say.
var protectedNamespaces = map[string]bool{
	"cattle-system": true, "kube-system": true, "kube-public": true, "default": true,
	harvesterNamespace: true, "cattle-fleet-system": true, "cattle-fleet-local-system": true,
}

// markDone records that the bundle is ready to download.
func (m *SupportBundleManager) markDone() {
	if m.context == nil || m.context.Err() == nil {
		m.bundleReady.Store(true)
	}
}

// afterStop runs once the manager's context is cancelled (SIGTERM/SIGINT).
// With --self-cleanup it removes the run's cluster objects when that is
// safe (see selfCleanup). It reports whether the run ended before the
// bundle was ready.
func (m *SupportBundleManager) afterStop() error {
	done := m.bundleReady.Load()
	if m.SelfCleanup && m.k8s != nil {
		ctx, cancel := context.WithTimeout(context.Background(), selfCleanupTimeout)
		defer cancel()
		podName := os.Getenv(ManagerPodNameEnv)
		if podName == "" {
			podName = hostname()
		}
		selfCleanup(ctx, m.k8s.Interface(), selfCleanupRun{
			namespace: m.PodNamespace,
			bundle:    m.BundleName,
			podName:   podName,
			harvester: m.harvesterMode(),
			done:      done,
			now:       time.Now(),
		})
	}
	if !done {
		return ErrInterrupted
	}
	return nil
}

type selfCleanupRun struct {
	namespace, bundle, podName string
	harvester                  bool
	// done: the bundle was ready when the manager was stopped
	done bool
	now  time.Time
}

// selfCleanup deletes, best effort, the objects of a run whose caller created
// a namespace for this run only, when its manager stops: the namespace, then
// the ClusterRoleBinding and the ClusterRole named like the pod's
// ServiceAccount. It is enabled with --self-cleanup, for callers that may not
// be around to clean up (a UI whose user closed the page). It only acts when
//   - the namespace carries ManagedNamespaceLabel=true and this run's bundle
//     label (never Harvester mode or a system namespace), and
//   - the bundle was ready (the end of the run: deadline or deletion), or the
//     Job's activeDeadlineSeconds expired. A pod stopped mid-run for another
//     reason (node drain, eviction) leaves everything in place, so the Job
//     can retry.
//
// NotFound and Forbidden count as done (Forbidden is logged). It returns
// the deleted objects.
func selfCleanup(ctx context.Context, cs kubernetes.Interface, run selfCleanupRun) []string {
	if run.harvester || run.namespace == "" || run.bundle == "" || protectedNamespaces[run.namespace] {
		return nil
	}
	ns, err := cs.CoreV1().Namespaces().Get(ctx, run.namespace, metav1.GetOptions{})
	if err != nil {
		logrus.WithError(err).Debug("Self-cleanup: cannot read the run namespace, nothing removed")
		return nil
	}
	if ns.Labels[ManagedNamespaceLabel] != "true" || ns.Labels[types.SupportBundleLabelKey] != run.bundle {
		return nil
	}

	var pod *corev1.Pod
	if run.podName != "" {
		if p, err := cs.CoreV1().Pods(run.namespace).Get(ctx, run.podName, metav1.GetOptions{}); err == nil {
			pod = p
		}
	}
	ctx, cancel := context.WithTimeout(ctx, cleanupBudget(pod))
	defer cancel()
	if !run.done && !jobDeadlineExceeded(ctx, cs, pod, run.now) {
		logrus.Info("Stopped before the bundle was ready and before the Job deadline: run objects kept for a retry")
		return nil
	}

	var deleted []string
	ok := func(what string, err error) {
		switch {
		case err == nil:
			deleted = append(deleted, what)
		case apierrors.IsNotFound(err):
		case apierrors.IsForbidden(err):
			// counted as done, but visible: the run's RBAC is incomplete
			logrus.WithError(err).Warnf("Self-cleanup: not allowed to delete %s", what)
		default:
			logrus.WithError(err).Warnf("Self-cleanup: cannot delete %s", what)
		}
	}
	// The namespace first: the ClusterRole (through its binding) is what
	// allows these deletions, so it goes last.
	ok("namespace/"+run.namespace, cs.CoreV1().Namespaces().Delete(ctx, run.namespace, metav1.DeleteOptions{}))
	if pod != nil && pod.Spec.ServiceAccountName != "" && pod.Spec.ServiceAccountName != "default" {
		name := pod.Spec.ServiceAccountName
		ok("clusterrolebinding/"+name, cs.RbacV1().ClusterRoleBindings().Delete(ctx, name, metav1.DeleteOptions{}))
		ok("clusterrole/"+name, cs.RbacV1().ClusterRoles().Delete(ctx, name, metav1.DeleteOptions{}))
	}
	logrus.Infof("Self-cleanup removed %v", deleted)
	return deleted
}

// jobDeadlineExceeded reports whether the Job that owns pod has passed its
// activeDeadlineSeconds: its DeadlineExceeded condition, or less than the
// pod's grace period left before the deadline.
func jobDeadlineExceeded(ctx context.Context, cs kubernetes.Interface, pod *corev1.Pod, now time.Time) bool {
	if pod == nil {
		return false
	}
	var jobName string
	for _, o := range pod.OwnerReferences {
		if o.Kind == "Job" {
			jobName = o.Name
		}
	}
	if jobName == "" {
		return false
	}
	job, err := cs.BatchV1().Jobs(pod.Namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		return false
	}
	for _, c := range job.Status.Conditions {
		if c.Status == corev1.ConditionTrue && (c.Reason == batchv1.JobReasonDeadlineExceeded ||
			(c.Type == batchv1.JobFailed && c.Reason == "DeadlineExceeded")) {
			return true
		}
	}
	if job.Spec.ActiveDeadlineSeconds == nil || job.Status.StartTime == nil {
		return false
	}
	grace := 30 * time.Second
	if pod.Spec.TerminationGracePeriodSeconds != nil {
		grace = time.Duration(*pod.Spec.TerminationGracePeriodSeconds) * time.Second
	}
	deadline := job.Status.StartTime.Add(time.Duration(*job.Spec.ActiveDeadlineSeconds) * time.Second)
	return !now.Before(deadline.Add(-grace))
}

// harvesterNamespace is where Harvester runs its manager.
const harvesterNamespace = "harvester-system"
