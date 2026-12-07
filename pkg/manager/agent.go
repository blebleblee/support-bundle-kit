package manager

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/rancher/support-bundle-kit/pkg/types"
)

const (
	// agentSELinuxType lets the agent read the host filesystem and journal on
	// SELinux enforcing hosts (SLE Micro, RHEL); ignored elsewhere.
	agentSELinuxType = "spc_t"
	linuxOSLabel     = "kubernetes.io/os"
)

type AgentDaemonSet struct {
	sbm *SupportBundleManager
	// targets are the only nodes the DaemonSet may run on; nil: every node
	// matching the node selector.
	targets []string
}

func (a *AgentDaemonSet) getDaemonSetName() string {
	return fmt.Sprintf("supportbundle-agent-%s", a.sbm.BundleName)
}

func (a *AgentDaemonSet) Create(image string, managerURL string) (*appsv1.DaemonSet, error) {
	dsName := a.getDaemonSetName()
	logrus.Debugf("Creating daemonset %s with image %s", dsName, image)

	// the manager pod owns the DaemonSet
	managerPod, err := a.findManagerPod()
	if err != nil {
		return nil, err
	}

	daemonSet := a.buildDaemonSet(image, managerURL, managerPod)

	created, err := a.sbm.k8s.CreateDaemonSets(a.sbm.PodNamespace, daemonSet)
	if !apierrors.IsAlreadyExists(err) {
		return created, err
	}
	// A DaemonSet of an earlier manager pod of this run (evicted, then retried
	// by the Job) is still there; its owner stays as a Failed pod, so it is
	// not garbage-collected. Replace it: its agents may target other nodes and
	// upload to the old manager's address.
	logrus.Warnf("Agent DaemonSet %s already exists (earlier manager pod), replacing it", dsName)
	if err := a.Cleanup(); err != nil {
		return nil, errors.Wrap(err, "cannot remove the agent DaemonSet of an earlier manager pod")
	}
	deadline := time.Now().Add(daemonSetReplaceTimeout)
	for {
		created, err = a.sbm.k8s.CreateDaemonSets(a.sbm.PodNamespace, daemonSet)
		if !apierrors.IsAlreadyExists(err) || time.Now().After(deadline) {
			return created, err
		}
		select {
		case <-a.sbm.stopped():
			return nil, errors.New("stopped while replacing the agent DaemonSet")
		case <-time.After(daemonSetReplaceInterval):
		}
	}
}

// How long Create waits for an earlier agent DaemonSet to go away.
var (
	daemonSetReplaceTimeout  = time.Minute
	daemonSetReplaceInterval = time.Second
)

// ManagerPodNameEnv names the manager's own pod. Callers set it from the
// downward API (fieldRef metadata.name); it is the reliable way to find the
// pod that owns the agent DaemonSet.
const ManagerPodNameEnv = "POD_NAME"

// managerPodGetter is the part of the API client findManagerPod needs.
type managerPodGetter interface {
	GetPodBy(namespace, name string) (*corev1.Pod, error)
	GetPodsListByLabels(namespace string, labels string) (*corev1.PodList, error)
}

// findManagerPod returns the manager's own pod, the owner of the agent
// DaemonSet: by POD_NAME, then by the historical labels
// app=support-bundle-manager,rancher/supportbundle=<bundle>, then by the
// host name (a pod's default host name is its name).
func (a *AgentDaemonSet) findManagerPod() (*corev1.Pod, error) {
	return findManagerPod(a.sbm.k8s, a.sbm.PodNamespace, a.sbm.BundleName, os.Getenv(ManagerPodNameEnv), hostname())
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

func findManagerPod(c managerPodGetter, ns, bundleName, podName, host string) (*corev1.Pod, error) {
	if podName != "" {
		pod, err := c.GetPodBy(ns, podName)
		if err == nil {
			return pod, nil
		}
		logrus.WithError(err).Warnf("Cannot get the manager pod %s/%s named by %s, trying labels", ns, podName, ManagerPodNameEnv)
	}

	labels := fmt.Sprintf("app=%s,%s=%s", types.SupportBundleManager, types.SupportBundleLabelKey, bundleName)
	pods, err := c.GetPodsListByLabels(ns, labels)
	if err == nil && len(pods.Items) == 1 {
		return &pods.Items[0], nil
	}
	var labelErr error
	switch {
	case err != nil:
		labelErr = err
	case len(pods.Items) == 0:
		labelErr = fmt.Errorf("no support bundle manager pod found with the labels %s", labels)
	default:
		labelErr = fmt.Errorf("%d pods have the labels %s", len(pods.Items), labels)
	}

	if host != "" && host != podName {
		if pod, gerr := c.GetPodBy(ns, host); gerr == nil {
			return pod, nil
		}
	}
	return nil, errors.Wrapf(labelErr, "cannot find the manager pod in namespace %s (set %s from the downward API)", ns, ManagerPodNameEnv)
}

func (a *AgentDaemonSet) buildDaemonSet(image string, managerURL string, managerPod *corev1.Pod) *appsv1.DaemonSet {
	dsName := a.getDaemonSetName()

	var ownerRefs []metav1.OwnerReference
	if managerPod != nil {
		ownerRefs = []metav1.OwnerReference{
			{
				Name:       managerPod.Name,
				Kind:       "Pod",
				UID:        managerPod.UID,
				APIVersion: "v1",
			},
		}
	}

	daemonSet := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            dsName,
			Namespace:       a.sbm.PodNamespace,
			OwnerReferences: ownerRefs,
		},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"app":                       types.SupportBundleAgent,
					types.SupportBundleLabelKey: a.sbm.BundleName,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app":                       types.SupportBundleAgent,
						types.SupportBundleLabelKey: a.sbm.BundleName,
					},
				},
				Spec: corev1.PodSpec{
					NodeSelector: a.sbm.getNodeSelector(),
					Tolerations:  a.sbm.getTaintToleration(),
					Containers: []corev1.Container{
						{
							Name:            "agent",
							Image:           image,
							Args:            []string{"/usr/bin/support-bundle-collector.sh"},
							ImagePullPolicy: corev1.PullPolicy(a.sbm.ImagePullPolicy),
							SecurityContext: &corev1.SecurityContext{
								Capabilities: &corev1.Capabilities{
									Add: []corev1.Capability{"SYSLOG"},
								},
							},
							Env: []corev1.EnvVar{
								{
									Name:  "SUPPORT_BUNDLE_HOST_PATH",
									Value: "/host",
								},
								{
									Name: "SUPPORT_BUNDLE_NODE_NAME",
									ValueFrom: &corev1.EnvVarSource{
										FieldRef: &corev1.ObjectFieldSelector{
											FieldPath: "spec.nodeName",
										},
									},
								},
								{
									Name:  "SUPPORT_BUNDLE_MANAGER_URL",
									Value: managerURL,
								},
								{
									Name:  "SUPPORT_BUNDLE_COLLECTOR",
									Value: a.sbm.SpecifyCollector,
								},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "host",
									MountPath: "/host",
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "host",
							VolumeSource: corev1.VolumeSource{
								HostPath: &corev1.HostPathVolumeSource{
									Path: "/",
								},
							},
						},
					},
				},
			},
		},
	}

	if a.sbm.RegistrySecret != "" {
		daemonSet.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{
			{
				Name: a.sbm.RegistrySecret,
			},
		}
	}

	if a.sbm.SpecifyCollector == "longhorn" || a.sbm.autoNodeCollectors() {
		a.prepareDaemonSetForLonghorn(daemonSet)
	}
	a.addOptionalEnv(daemonSet, managerPod)
	if a.sbm.AgentHardened {
		a.harden(daemonSet)
	}
	if a.sbm.NodeTargeting {
		spec := &daemonSet.Spec.Template.Spec
		spec.NodeSelector = a.agentNodeSelector()
		spec.Affinity = a.agentAffinity()
	}

	return daemonSet
}

// prepareDaemonSetForLonghorn gives collector-longhorn the host's process
// namespace and its log path. The automatic node collectors
// (--node-collectors=auto) run collector-longhorn too, and collector-rke2
// reads the host's network namespace through hostPID.
func (a *AgentDaemonSet) prepareDaemonSetForLonghorn(daemonSet *appsv1.DaemonSet) {
	daemonSet.Spec.Template.Spec.HostPID = true
	daemonSet.Spec.Template.Spec.Containers[0].Env = append(daemonSet.Spec.Template.Spec.Containers[0].Env, corev1.EnvVar{
		Name:  "LONGHORN_LOG_PATH",
		Value: os.Getenv("LONGHORN_LOG_PATH"),
	})
}

// addOptionalEnv passes the opt-in settings to the agents. Each variable is
// only set when its option is on, so a default run has the same agent spec
// as before these options existed.
func (a *AgentDaemonSet) addOptionalEnv(daemonSet *appsv1.DaemonSet, managerPod *corev1.Pod) {
	c := &daemonSet.Spec.Template.Spec.Containers[0]
	add := func(name, value string) {
		c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: value})
	}
	if a.sbm.NodeSupportconfig {
		add(NodeSupportconfigEnv, "true")
	}
	if a.sbm.AccessToken != "" {
		c.Env = append(c.Env, agentAccessTokenEnv(managerPod, a.sbm.AccessToken, a.sbm.AccessTokenFromFlag))
	}
	if a.sbm.Redact {
		add(RedactEnv, "true")
	}
	if a.sbm.autoNodeCollectors() {
		add(NodeCollectorsEnv, NodeCollectorsAuto)
	}
	if mode := a.sbm.agentCollectorMode(); mode != "" {
		add(CollectorModeEnv, mode)
	}
}

// harden applies the hardened agent pod spec (--agent-hardened): no API
// token, the host's process namespace (journal, processes, nsenter), the
// SELinux type that may read the host, bounded memory and disk, a bounded
// working directory, and a read-only host mount unless supportconfig must
// write to the host.
func (a *AgentDaemonSet) harden(daemonSet *appsv1.DaemonSet) {
	spec := &daemonSet.Spec.Template.Spec
	spec.AutomountServiceAccountToken = &noAutomount
	spec.HostPID = true
	c := &spec.Containers[0]
	c.SecurityContext.SELinuxOptions = &corev1.SELinuxOptions{Type: agentSELinuxType}
	c.Resources = a.agentResources()
	c.VolumeMounts = []corev1.VolumeMount{a.hostVolumeMount(), {
		Name:      "cache",
		MountPath: agentCachePath,
	}}
	// the agent's working directory, bounded so a large node bundle cannot
	// fill the node's disk
	spec.Volumes = append([]corev1.Volume{{
		Name: "cache",
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: a.cacheSizeLimit()},
		},
	}}, spec.Volumes...)
}

var noAutomount = false

// AccessTokenEnv carries the per-run access token to the manager and agents.
const AccessTokenEnv = "SUPPORT_BUNDLE_ACCESS_TOKEN"

// agentAccessTokenEnv returns the agents' access token variable. When the
// manager reads the token from a Secret (env valueFrom.secretKeyRef in its
// own pod), the agents read the same Secret, so the token never appears in
// the DaemonSet spec. The literal value is used when --access-token was
// given (fromFlag: the Secret may hold another value), when there is no
// manager pod or no such Secret, and when containers of the pod reference
// different Secrets (the manager's own container cannot be told apart).
func agentAccessTokenEnv(managerPod *corev1.Pod, token string, fromFlag bool) corev1.EnvVar {
	literal := corev1.EnvVar{Name: AccessTokenEnv, Value: token}
	if fromFlag || managerPod == nil {
		return literal
	}
	var ref *corev1.SecretKeySelector
	for _, c := range managerPod.Spec.Containers {
		for _, e := range c.Env {
			if e.Name != AccessTokenEnv {
				continue
			}
			if e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
				return literal
			}
			if ref != nil && (ref.Name != e.ValueFrom.SecretKeyRef.Name || ref.Key != e.ValueFrom.SecretKeyRef.Key) {
				return literal
			}
			ref = e.ValueFrom.SecretKeyRef
		}
	}
	if ref == nil {
		return literal
	}
	return corev1.EnvVar{Name: AccessTokenEnv, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: ref.DeepCopy()}}
}

// agentMemoryRequest is what the agent asks the scheduler for; it uses far
// more only while supportconfig runs.
const agentMemoryRequest = "64Mi"

// agentCachePath is the collector script's default working directory
// (SUPPORT_BUNDLE_CACHE_PATH unset).
const agentCachePath = "/tmp/support-bundle"

// cacheSizeLimit bounds the agent's working directory. Supportconfig copies
// its archive there, so it gets more room.
func (a *AgentDaemonSet) cacheSizeLimit() *resource.Quantity {
	q := resource.MustParse("2Gi")
	if a.hostMountWritable() {
		q = resource.MustParse("4Gi")
	}
	return &q
}

// agentResources caps the agent's memory and disk, leaving room for
// supportconfig, which runs inside the agent's cgroup when the host mount is
// writable.
func (a *AgentDaemonSet) agentResources() corev1.ResourceRequirements {
	memLimit := "512Mi"
	if a.hostMountWritable() {
		memLimit = "2Gi"
	}
	// The disk limit covers the working directory plus the container's own
	// layer and logs; above it the kubelet evicts the agent, which the
	// manager reports for that node.
	diskLimit := a.cacheSizeLimit().DeepCopy()
	diskLimit.Add(resource.MustParse("512Mi"))
	// Small explicit requests: without them Kubernetes sets each request to
	// its limit (512Mi or 2Gi of memory), and on a node fully allocated by
	// VMs or workloads the agent stays Pending and the node is missing from
	// the bundle. The disk request keeps the agent off nodes without
	// allocatable ephemeral storage.
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceMemory:           resource.MustParse(agentMemoryRequest),
			corev1.ResourceEphemeralStorage: resource.MustParse("64Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory:           resource.MustParse(memLimit),
			corev1.ResourceEphemeralStorage: diskLimit,
		},
	}
}

// agentAffinity pins the agents to the target nodes, if any.
func (a *AgentDaemonSet) agentAffinity() *corev1.Affinity {
	if len(a.targets) == 0 {
		return nil
	}
	return agentNodeAffinity(a.targets)
}

// agentNodeSelector returns the user's node selector, limited to Linux nodes
// unless the user chose an OS explicitly (with --node-targeting). Agent
// pods on Windows nodes never start and would make the manager wait for the full node timeout.
func (a *AgentDaemonSet) agentNodeSelector() map[string]string {
	selector := a.sbm.getNodeSelector()
	if _, ok := selector[linuxOSLabel]; !ok {
		selector[linuxOSLabel] = "linux"
	}
	return selector
}

// hostMountWritable reports whether the hardened agent needs to write to the
// host. Only supportconfig does (it writes its archive to the host's
// /var/log), which happens in Harvester mode and when explicitly requested.
func (a *AgentDaemonSet) hostMountWritable() bool {
	return a.sbm.NodeSupportconfig || a.sbm.harvesterMode()
}

// hostVolumeMount mounts the host root. Read-only mounts are made recursively
// read-only where the runtime supports it (Kubernetes 1.30+); elsewhere the
// field is ignored and sub-mounts stay writable, see the docs.
func (a *AgentDaemonSet) hostVolumeMount() corev1.VolumeMount {
	m := corev1.VolumeMount{
		Name:      "host",
		MountPath: "/host",
		ReadOnly:  !a.hostMountWritable(),
	}
	if m.ReadOnly {
		rro := corev1.RecursiveReadOnlyIfPossible
		m.RecursiveReadOnly = &rro
	}
	return m
}

// Collector modes passed to the agent in SUPPORT_BUNDLE_COLLECTOR_MODE
// (--collector-mode). The agent only uses them with --node-collectors=auto.
const (
	CollectorModeHarvester = "harvester"
	CollectorModeLight     = "light"
)

// Agent environment variables of the opt-in options.
const (
	CollectorModeEnv     = "SUPPORT_BUNDLE_COLLECTOR_MODE"
	RedactEnv            = "SUPPORT_BUNDLE_REDACT"
	NodeCollectorsEnv    = "SUPPORT_BUNDLE_NODE_COLLECTORS"
	NodeSupportconfigEnv = "SUPPORT_BUNDLE_NODE_SUPPORTCONFIG"
)

// NodeCollectorsAuto selects the node collectors by what the node runs
// (collector-rke2 on any distribution, collector-longhorn where Longhorn
// logs exist) instead of by the OS ID.
const NodeCollectorsAuto = "auto"

func (m *SupportBundleManager) autoNodeCollectors() bool {
	return strings.EqualFold(strings.TrimSpace(m.NodeCollectors), NodeCollectorsAuto)
}

// harvesterMode reports whether --collector-mode=harvester was given.
func (m *SupportBundleManager) harvesterMode() bool {
	return strings.EqualFold(strings.TrimSpace(m.CollectorMode), CollectorModeHarvester)
}

// agentCollectorMode is the mode passed to the agents: the explicit
// --collector-mode, or "light" with the automatic node collectors. Empty
// when neither applies: the agent then selects its collector by the OS ID
// as it always did.
func (m *SupportBundleManager) agentCollectorMode() string {
	mode := strings.ToLower(strings.TrimSpace(m.CollectorMode))
	if mode == "" && m.autoNodeCollectors() {
		return CollectorModeLight
	}
	return mode
}

// validateOptions rejects unknown option values.
func (m *SupportBundleManager) validateOptions() error {
	switch strings.ToLower(strings.TrimSpace(m.CollectorMode)) {
	case "", CollectorModeHarvester, CollectorModeLight:
	default:
		return fmt.Errorf("invalid collector mode %q (harvester or light)", m.CollectorMode)
	}
	switch strings.ToLower(strings.TrimSpace(m.NodeCollectors)) {
	case "", NodeCollectorsAuto:
	default:
		return fmt.Errorf("invalid node collectors %q (auto, or empty for the selection by OS)", m.NodeCollectors)
	}
	return nil
}

func (a *AgentDaemonSet) Cleanup() error {
	dsName := a.getDaemonSetName()
	err := a.sbm.k8s.DeleteDaemonSets(a.sbm.PodNamespace, dsName)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
