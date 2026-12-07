package manager

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/rancher/wrangler/pkg/signals"
	"github.com/sirupsen/logrus"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
	"github.com/rancher/support-bundle-kit/pkg/manager/secretscan"
	"github.com/rancher/support-bundle-kit/pkg/types"
	"github.com/rancher/support-bundle-kit/pkg/utils"
)

type SupportBundleManager struct {
	Namespaces           []string
	BundleName           string
	bundleFileName       string
	CustomBundleFileName string
	OutputDir            string
	WaitTimeout          time.Duration
	ManagerPodIP         string
	Standalone           bool
	ImageName            string
	ImagePullPolicy      string
	KubeConfig           string
	PodNamespace         string
	NodeSelector         string
	TaintToleration      string
	RegistrySecret       string
	IssueURL             string
	Description          string
	NodeTimeout          time.Duration

	ExcludeResources    []schema.GroupResource
	ExcludeResourceList []string
	BundleCollectors    []string
	SpecifyCollector    string
	NodeSupportconfig   bool
	// AccessToken, when set, is required for /bundle and /nodes requests
	// and is handed to the agents for their uploads.
	AccessToken string
	// AccessTokenFromFlag is set when --access-token was given on the
	// command line. The agents then get the literal value: a Secret the
	// manager's pod references may hold another one.
	AccessTokenFromFlag bool
	// NodeBundleMaxBytes limits one uploaded node bundle (0: no limit).
	NodeBundleMaxBytes int64
	// NodeUploadBudgetBytes limits all accepted node bundles together
	// (0: no limit).
	NodeUploadBudgetBytes int64
	// PodLogTimeout bounds the whole pod log collection (0: no limit).
	PodLogTimeout time.Duration
	// PodLogStreamTimeout bounds a single container log (0: no limit).
	PodLogStreamTimeout time.Duration
	// PodLogLimitBytes and PodLogTailLines cap a single container log
	// (0: the whole log).
	PodLogLimitBytes int64
	PodLogTailLines  int64
	// SkipUnreadyNodePods skips the logs of pods on nodes that are not
	// Ready (their kubelet would only time out).
	SkipUnreadyNodePods bool
	// InitContainerLogs collects init container logs too.
	InitContainerLogs bool
	// ListRequestTimeout and ListResourceTimeout bound one list request and
	// all pages of one resource (0: no limit).
	ListRequestTimeout  time.Duration
	ListResourceTimeout time.Duration

	// Redact masks credentials in collected objects and pod logs, and has
	// the agents mask host configs and logs.
	Redact bool
	// SecretScan reports credential-shaped strings left in the bundle
	// (secret-scan.txt) before packaging.
	SecretScan bool
	// SecretScanOptions bound the scan before packaging (zero: defaults).
	SecretScanOptions secretscan.Options
	// ExcludeRancherCredentials also excludes the Rancher and Fleet resource
	// types that hold credentials (RancherCredentialResources).
	ExcludeRancherCredentials bool
	// NodeCollectors "auto" selects the node collectors by what the node
	// runs instead of by its OS ID.
	NodeCollectors string
	// CollectorMode is "harvester" or "light" (empty: not set).
	CollectorMode string
	// AgentHardened applies the hardened agent pod spec.
	AgentHardened bool
	// NodeTargeting runs agents only on nodes that can run them, gives up
	// nodes that fail while waiting, and always removes the agents.
	NodeTargeting bool
	// SelfCleanup removes the run's own namespace and cluster RBAC when the
	// manager stops (see selfCleanup for the guards).
	SelfCleanup bool
	// StrictExit makes the process fail: exit 1 when the run cannot start,
	// 143 when it is stopped before the bundle is ready.
	StrictExit bool

	context context.Context
	// bundleReady is set when the bundle is ready (phase done) before a stop signal
	bundleReady atomic.Bool

	restConfig *rest.Config
	k8s        *client.KubernetesClient
	k8sMetrics *client.MetricsClient
	discovery  *client.DiscoveryClient

	state  StateStoreInterface
	status ManagerStatus

	ch            chan struct{}
	done          bool
	nodesLock     sync.Mutex
	expectedNodes map[string]string
	// allowedNodes are the nodes that may upload a bundle; nil until the
	// node phase has chosen its target nodes.
	allowedNodes map[string]bool
	// receivedNodes are the nodes whose bundle arrived in this phase.
	receivedNodes map[string]bool
	// nodeAPIOverride and checkPendingNodes replace the API client and the
	// pending node check in tests.
	nodeAPIOverride   agentNodeAPI
	checkPendingNodes func(pending []string) map[string]string

	uploadLock    sync.Mutex
	uploadedBytes int64
	uploadSizes   map[string]int64

	// initErr is set when the run could not start at all (bad options,
	// no API access); the process then exits non-zero.
	initErr error
}

// DefaultExcludeResources are never collected.
var DefaultExcludeResources = []schema.GroupResource{
	{Group: v1.GroupName, Resource: "secrets"},
}

// RancherCredentialResources are the Rancher and Fleet types that store
// tokens, passwords or rendered secret manifests in plain fields. They are
// excluded with --exclude-rancher-credentials. hack/collect-standalone.sh
// keeps the same list for its RBAC rules (a test checks it).
var RancherCredentialResources = []schema.GroupResource{
	{Group: "management.cattle.io", Resource: "tokens"},
	{Group: "management.cattle.io", Resource: "clusterregistrationtokens"},
	{Group: "management.cattle.io", Resource: "samltokens"},
	// auth provider configs: LDAP service account passwords, OAuth client
	// secrets and SAML keys of older Rancher versions are inline
	{Group: "management.cattle.io", Resource: "authconfigs"},
	// per-user group memberships and external identities (userattributes),
	// UI preferences, and OIDC provider clients (client secrets)
	{Group: "management.cattle.io", Resource: "userattributes"},
	{Group: "management.cattle.io", Resource: "preferences"},
	{Group: "management.cattle.io", Resource: "oidcclients"},
	{Group: "fleet.cattle.io", Resource: "contents"},
	// agent registration tokens of downstream clusters
	{Group: "fleet.cattle.io", Resource: "clusterregistrationtokens"},
	{Group: "ext.cattle.io", Resource: "tokens"},
	{Group: "ext.cattle.io", Resource: "kubeconfigs"},
	// imperative requests carrying the current and new password
	{Group: "ext.cattle.io", Resource: "passwordchangerequests"},
	// Not confirmed to exist in every Rancher version; excluded defensively,
	// an exclusion of an absent resource is a no-op.
	{Group: "ext.cattle.io", Resource: "cloudcredentials"},
}

type RunPhase struct {
	Name types.ManagerPhase
	Run  func() error
}

func (m *SupportBundleManager) check() error {
	if len(m.Namespaces) == 0 || len(m.Namespaces[0]) == 0 {
		return errors.New("namespace is not specified")
	}
	if m.BundleName == "" {
		return errors.New("support bundle name is not specified")
	}
	if m.ManagerPodIP == "" {
		return errors.New("manager pod IP is not specified")
	}
	if m.ImageName == "" {
		return errors.New("image name is not specified")
	}
	if m.ImagePullPolicy == "" {
		return errors.New("image pull policy is not specified")
	}
	if m.OutputDir == "" {
		m.OutputDir = filepath.Join(os.TempDir(), "support-bundle-kit")
	}
	if err := os.MkdirAll(m.getWorkingDir(), os.FileMode(0755)); err != nil {
		return err
	}
	return nil
}

func (m *SupportBundleManager) getWorkingDir() string {
	return filepath.Join(m.OutputDir, "bundle")
}

func (m *SupportBundleManager) getBundlefile() string {
	return filepath.Join(m.OutputDir, m.bundleFileName)
}

func (m *SupportBundleManager) getBundlefilesize() (int64, error) {
	finfo, err := os.Stat(m.getBundlefile())
	if err != nil {
		return 0, err
	}
	return finfo.Size(), nil
}

func (m *SupportBundleManager) Run() error {
	requiredPhases := []RunPhase{
		{
			types.ManagerPhaseInit,
			m.phaseInit,
		},
		{
			types.ManagerPhaseClusterBundle,
			m.phaseCollectClusterBundle,
		},

		{
			types.ManagerPhaseNodeBundle,
			m.phaseCollectNodeBundles,
		},
	}

	// optionalPhases should have independent phases
	// if logic is dependent, put it into one function
	optionalPhases := []RunPhase{
		{
			types.ManagerPhasePrometheusBundle,
			m.phaseCollectPrometheusBundle,
		},
	}

	postPhases := []RunPhase{
		{
			types.ManagerPhasePackaging,
			m.phasePackaging,
		},
		{
			types.ManagerPhaseDone,
			m.phaseDone,
		},
	}

	m.status.Lock()
	m.status.BundleName = m.BundleName
	m.status.Unlock()

	// The signal context exists before the first phase, so a stop during
	// any phase is seen at once.
	if m.context == nil {
		m.context = signals.SetupSignalContext()
	}
	phases := func() { m.runAllPhases(requiredPhases, optionalPhases, postPhases) }
	if !m.StrictExit {
		// The historical behaviour: run the phases, then serve the bundle
		// until the manager is stopped, and exit 0.
		phases()
		<-m.context.Done()
		_ = m.afterStop()
		return nil
	}
	return m.runUntilStopped(phases)
}

// runUntilStopped runs the phases in the background and returns when the
// manager is stopped: at once when the signal arrives during a phase (the
// phases are abandoned with the process), else after the phases, when the
// signal comes. A failed init returns its error without waiting.
func (m *SupportBundleManager) runUntilStopped(phases func()) error {
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		phases()
	}()
	select {
	case <-finished:
		if m.initErr != nil {
			// Nothing has started (no HTTP server, no agents): fail visibly
			// so the Job or Deployment reports the error instead of idling.
			return m.initErr
		}
		<-m.context.Done()
	case <-m.context.Done():
		logrus.Warn("Stopped during collection")
	}
	return m.afterStop()
}

// stopped is closed when the manager is stopped (nil without a context).
func (m *SupportBundleManager) stopped() <-chan struct{} {
	if m.context == nil {
		return nil
	}
	return m.context.Done()
}

func (m *SupportBundleManager) runAllPhases(requiredPhases []RunPhase, optionalPhases []RunPhase, postPhases []RunPhase) {
	progressCount := 0
	maxProgressCount := len(requiredPhases) + len(optionalPhases) + len(postPhases)

	for _, phase := range requiredPhases {
		if err := m.runPhase(phase, &progressCount, maxProgressCount, true); err != nil {
			logrus.Errorf("Failed to run requiredPhases %s: %s", phase.Name, err.Error())
			return
		}
	}

	for _, phase := range optionalPhases {
		if err := m.runPhase(phase, &progressCount, maxProgressCount, false); err != nil {
			logrus.Errorf("Failed to run optionalPhases %s: %s, but error is skiped", phase.Name, err.Error())
			// Since it's optional, don't return error.
			continue
		}
	}

	for _, phase := range postPhases {
		if err := m.runPhase(phase, &progressCount, maxProgressCount, true); err != nil {
			logrus.Errorf("Failed to run postPhases %s: %s", phase.Name, err.Error())
			return
		}
	}
}

func (m *SupportBundleManager) runPhase(phase RunPhase, progressCount *int, maxProgressCount int, setError bool) error {
	logrus.Infof("Running phase %s", phase.Name)
	m.status.SetPhase(phase.Name)

	err := phase.Run()
	if err != nil {
		if setError {
			m.status.SetError(err.Error())
			logrus.Errorf("Failed to run phase %s: %s", phase.Name, err.Error())
			return err
		}
	}

	*progressCount++
	progress := 100 * (*progressCount) / maxProgressCount
	m.status.SetProgress(progress)

	if err == nil {
		logrus.Infof("Succeed to run phase %s. Progress (%d).", phase.Name, progress)
	}
	return err
}

// setCollectionDefaults adds the default collectors and resource exclusions.
func (m *SupportBundleManager) setCollectionDefaults() {
	client.ListRequestTimeout = m.ListRequestTimeout
	client.ListResourceBudget = m.ListResourceTimeout
	client.PodLogLimitBytes = m.PodLogLimitBytes
	client.PodLogTailLines = m.PodLogTailLines
	m.BundleCollectors = append(m.BundleCollectors, "cluster", "default")
	m.ExcludeResources = append([]schema.GroupResource{}, DefaultExcludeResources...)
	if m.ExcludeRancherCredentials {
		m.ExcludeResources = append(m.ExcludeResources, RancherCredentialResources...)
	}
	for _, res := range m.ExcludeResourceList {
		gr := schema.ParseGroupResource(res)
		if !gr.Empty() {
			m.ExcludeResources = append(m.ExcludeResources, gr)
		}
	}
}

func (m *SupportBundleManager) phaseInit() error {
	// Init default collector
	m.setCollectionDefaults()
	if err := m.validateOptions(); err != nil {
		m.initErr = err
		return err
	}
	if err := m.check(); err != nil {
		m.initErr = err
		return err
	}

	if m.context == nil {
		m.context = signals.SetupSignalContext()
	}
	err := m.initClients()
	if err != nil {
		m.initErr = err
		return err
	}

	m.PodNamespace = utils.PodNamespace()

	m.initStateStore()

	state, err := m.state.GetState(m.PodNamespace, m.BundleName)
	if err != nil {
		return err
	}
	if state != types.SupportBundleStateGenerating {
		return fmt.Errorf("invalid start state %s", state)
	}

	// create a http server to
	// (1) provide status to controller
	// (2) accept node bundles from agent daemonset
	s := HttpServer{
		context: m.context,
		manager: m,
	}

	go s.Run(m)

	return nil
}

func (m *SupportBundleManager) phaseCollectClusterBundle() error {
	cluster := NewCluster(m.context, m)
	bundleName, err := cluster.GenerateClusterBundle(m.getWorkingDir())
	if err != nil {
		return errors.Wrap(err, "fail to generate cluster bundle")
	}
	m.bundleFileName = bundleName
	return nil
}

func (m *SupportBundleManager) phaseCollectPrometheusBundle() error {
	pods, err := m.k8s.GetPodsListByLabels("cattle-monitoring-system", "app.kubernetes.io/name=prometheus")
	if err != nil {
		if apierrors.IsNotFound(err) {
			logrus.Info("prometheus pods not found")
			return nil
		}

		return errors.Wrap(err, "failed to get prometheus pods")
	}

	if len(pods.Items) == 0 {
		logrus.Info("prometheus pods not found")
		return nil
	}

	if len(pods.Items) > 1 {
		return fmt.Errorf("multiple %d prometheus pods found", len(pods.Items))
	}

	targetPod := pods.Items[0]
	p, err := utils.NewPrometheus(targetPod.Status.PodIP)
	if err != nil {
		logrus.Debugf("host: %s, port: %d", targetPod.Status.PodIP, utils.PrometheusPort)
		return errors.Wrap(err, "failed to new prometheus")
	}

	alerts, err := p.GetAlerts(m.context)
	if err != nil {
		return errors.Wrap(err, "failed to get prometheus alert")
	}

	b, err := json.MarshalIndent(alerts, "", "\t")
	if err != nil {
		return errors.Wrap(err, "failed to marshal prometheus alert")
	}

	if err := os.WriteFile(fmt.Sprintf("%s/prometheus-alerts.json", m.getWorkingDir()), b, 0644); err != nil {
		return errors.Wrap(err, "failed to write prometheus alert")
	}

	return nil
}

func (m *SupportBundleManager) phaseCollectNodeBundles() error {
	err := m.collectNodeBundles()
	if err != nil {
		// The run continues: a bundle with only cluster data is still
		// useful. The failure is recorded in the bundle and in /status so
		// a bundle without nodes/ is never mistaken for a complete one.
		m.recordNodeError("Node collection failed, the bundle has no node data: %v\n", err)
	}
	return nil
}

func (m *SupportBundleManager) phasePackaging() error {
	if m.SecretScan {
		m.scanSecrets()
	}
	return m.compressBundle()
}

// scanSecrets reports credential-shaped strings left in the bundle. It never
// changes collected files and never fails packaging.
func (m *SupportBundleManager) scanSecrets() {
	res, err := secretscan.Scan(m.getWorkingDir(), m.SecretScanOptions)
	if err != nil {
		logrus.WithError(err).Warn("Secret scan did not complete")
	}
	if res == nil {
		return
	}
	if err := secretscan.WriteReport(m.getWorkingDir(), res); err != nil {
		logrus.WithError(err).Warn("Failed to write the secret scan report")
	}
	m.status.SetSecretScanFindings(len(res.Findings))
	logrus.Infof("Secret scan: %d findings in %d files (%s)", len(res.Findings), res.FilesScanned, res.Duration)
}

func (m *SupportBundleManager) phaseDone() error {
	logrus.Infof("Support bundle %s ready to download", m.getBundlefile())
	m.markDone()
	return nil
}

func (m *SupportBundleManager) initClients() error {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	return m.initClientsForConfig(cfg)
}

// initClientsForConfig builds the API clients from cfg. Split out of
// initClients so the cluster phase can run against any rest.Config (the
// simulator round-trip test uses an admin kubeconfig).
func (m *SupportBundleManager) initClientsForConfig(cfg *rest.Config) error {
	var err error
	m.restConfig = cfg

	m.k8s, err = client.NewKubernetesClient(m.context, m.restConfig)
	if err != nil {
		return err
	}

	m.k8sMetrics, err = client.NewMetricsClient(m.context, m.restConfig)
	if err != nil {
		return err
	}

	m.discovery, err = client.NewDiscoveryClient(m.context, m.restConfig)
	if err != nil {
		return err
	}
	return nil
}

func (m *SupportBundleManager) initStateStore() {
	m.state = NewLocalStore(m.PodNamespace, m.BundleName)
}

// recordNodeError appends a line to the bundle's error log and a short
// message to the NodeErrors of /status.
func (m *SupportBundleManager) recordNodeError(format string, args ...interface{}) {
	msg := strings.TrimSpace(fmt.Sprintf(format, args...))
	logrus.Warn(msg)
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	m.status.AddNodeError(msg)
	f, err := os.OpenFile(filepath.Join(m.getWorkingDir(), "bundleGenerationError.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer func() {
		_ = f.Close()
	}()
	_, _ = fmt.Fprintf(f, format, args...)
}

// nodeAllowed reports whether node may upload a bundle: any node until the
// agent pods are known, then only the nodes running an agent.
func (m *SupportBundleManager) nodeAllowed(node string) bool {
	m.nodesLock.Lock()
	defer m.nodesLock.Unlock()
	return m.allowedNodes == nil || m.allowedNodes[node]
}

func (m *SupportBundleManager) verifyNodeBundle(file string) error {
	f, err := zip.OpenReader(file)
	if err == nil {
		_ = f.Close()
	}
	return err
}

func (m *SupportBundleManager) compressBundle() error {
	bundleDir := strings.TrimSuffix(m.bundleFileName, filepath.Ext(m.getBundlefile()))
	bundleDirPath := filepath.Join(m.OutputDir, bundleDir)
	err := os.Rename(m.getWorkingDir(), bundleDirPath)
	if err != nil {
		return errors.Wrap(err, "fail to compress bundle")
	}
	if err := zipAndRemove(m.getBundlefile(), m.OutputDir, bundleDir); err != nil {
		return errors.Wrap(err, "fail to compress bundle")
	}

	size, err := m.getBundlefilesize()
	if err != nil {
		return errors.Wrap(err, "fail to get bundle file size")
	}
	m.status.SetFileinfo(m.bundleFileName, size)
	return nil
}

// agentFailedCreateGrace is how long the DaemonSet controller gets to create
// the first agent pod before its FailedCreate events are checked.
var agentFailedCreateGrace = 30 * time.Second

// noAgentPodsMessage explains why the agent DaemonSet has no pods. failed is
// true when the events show the controller could not create them.
func noAgentPodsMessage(events *v1.EventList, evErr error, desired int32) (msg string, failed bool) {
	if evErr == nil && events != nil {
		var latest *v1.Event
		for i := range events.Items {
			e := &events.Items[i]
			if e.Reason != "FailedCreate" {
				continue
			}
			if latest == nil || eventTime(e).After(eventTime(latest)) {
				latest = e
			}
		}
		if latest != nil {
			reason := strings.TrimSpace(latest.Message)
			if len(reason) > 400 {
				reason = reason[:400] + "..."
			}
			return "agent DaemonSet created no pods: FailedCreate: " + reason, true
		}
	}
	msg = "agent DaemonSet created no pods"
	switch {
	case desired == 0:
		msg += " (no node matches its node selector and tolerations)"
	case evErr != nil:
		msg += fmt.Sprintf(" (its events are not readable: %v)", evErr)
	}
	return msg, false
}

func eventTime(e *v1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	default:
		return e.CreationTimestamp.Time
	}
}

// splitAgentPods returns the pods of the agent DaemonSet dsName that are
// scheduled, and the target nodes of those that are not. Pods of other
// owners (other runs) are ignored.
func splitAgentPods(pods []v1.Pod, dsName string) ([]v1.Pod, []string) {
	var scheduled []v1.Pod
	var unscheduled []string
	for _, pod := range pods {
		owned := false
		for _, ref := range pod.OwnerReferences {
			if ref.Kind == "DaemonSet" && ref.Name == dsName {
				owned = true
			}
		}
		if !owned {
			continue
		}
		if pod.Spec.NodeName != "" {
			scheduled = append(scheduled, pod)
			continue
		}
		if node := daemonPodTargetNode(&pod); node != "" {
			unscheduled = append(unscheduled, node)
		} else {
			unscheduled = append(unscheduled, "pod "+pod.Name)
		}
	}
	sort.Strings(unscheduled)
	return scheduled, unscheduled
}

// daemonPodTargetNode returns the node a DaemonSet pod is meant for: the
// DaemonSet controller pins each pod with a metadata.name node affinity.
func daemonPodTargetNode(pod *v1.Pod) string {
	aff := pod.Spec.Affinity
	if aff == nil || aff.NodeAffinity == nil || aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return ""
	}
	for _, term := range aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		for _, f := range term.MatchFields {
			if f.Key == "metadata.name" && len(f.Values) == 1 {
				return f.Values[0]
			}
		}
	}
	return ""
}

func (m *SupportBundleManager) getNodeSelector() map[string]string {
	nodeSelector := map[string]string{}
	if m.NodeSelector != "" {
		// parse key1=value1,key2=value2,...
		for _, s := range strings.Split(m.NodeSelector, ",") {
			kv := strings.Split(s, "=")
			if len(kv) != 2 {
				logrus.Warnf("Unable to parse %s", s)
				continue
			}
			nodeSelector[kv[0]] = kv[1]
		}
	}
	return nodeSelector
}

func (m *SupportBundleManager) getTaintToleration() []v1.Toleration {
	taintToleration := []v1.Toleration{}

	m.TaintToleration = strings.ReplaceAll(m.TaintToleration, " ", "")
	if m.TaintToleration == "" {
		return taintToleration
	}

	tolerationList := strings.Split(m.TaintToleration, ",")
	for _, toleration := range tolerationList {
		toleration, err := parseToleration(toleration)
		if err != nil {
			logrus.WithError(err).Warnf("Invalid toleration: %s", toleration)
			continue
		}
		taintToleration = append(taintToleration, *toleration)
	}
	return taintToleration
}

func parseToleration(taintToleration string) (*v1.Toleration, error) {
	// The schema should be `key=value:effect` or `key:effect`
	parts := strings.Split(taintToleration, ":")
	if len(parts) != 2 {
		return nil, fmt.Errorf("missing key/value and effect pair")
	}

	// parse `key=value` or `key`
	key, value, operator := "", "", v1.TolerationOperator("")
	pair := strings.Split(parts[0], "=")
	switch len(pair) {
	case 1:
		key, value, operator = parts[0], "", v1.TolerationOpExists
	case 2:
		key, value, operator = pair[0], pair[1], v1.TolerationOpEqual
	}

	effect := v1.TaintEffect(parts[1])
	switch effect {
	case "", v1.TaintEffectNoExecute, v1.TaintEffectNoSchedule, v1.TaintEffectPreferNoSchedule:
	default:
		return nil, fmt.Errorf("invalid effect: %v", parts[1])
	}

	return &v1.Toleration{
		Key:      key,
		Value:    value,
		Operator: operator,
		Effect:   effect,
	}, nil
}
