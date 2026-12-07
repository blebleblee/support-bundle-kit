package manager

import (
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/rancher/support-bundle-kit/pkg/types"
)

// Node collection
//
// By default the agent DaemonSet runs on every node matching the node
// selector and tolerations. Once its pods are scheduled, the manager waits
// for the bundles of the nodes that are Ready and whose network is available,
// until the node timeout, and then removes the DaemonSet.
//
// With --node-targeting the DaemonSet only targets the nodes that can run an
// agent when the phase starts: Linux, Ready, without disk or PID pressure or
// network trouble, and without a taint the agent does not tolerate. A
// required node affinity names them, so the DaemonSet never places a pod on
// a dead node (DaemonSet pods tolerate unreachable/not-ready forever, and
// such a pod never terminates). Every other node is reported in NodeErrors
// with the reason. While waiting, a node that goes NotReady or whose agent
// fails is given up after two checks in a row, and the DaemonSet is removed
// whatever happened. The expected and allowed nodes are set before the
// DaemonSet exists: agents on fast nodes upload within a second of starting.

// agentNodeAPI is the part of the API client node collection needs.
type agentNodeAPI interface {
	GetNodesListByLabels(labels string) (*v1.NodeList, error)
	GetNodeBy(name string) (*v1.Node, error)
	GetPodsListByLabels(namespace string, labels string) (*v1.PodList, error)
	GetDaemonSetBy(namespace, name string) (*appsv1.DaemonSet, error)
	GetEventsFor(namespace, kind, name string) (*v1.EventList, error)
}

func (m *SupportBundleManager) nodeAPI() agentNodeAPI {
	if m.nodeAPIOverride != nil {
		return m.nodeAPIOverride
	}
	if m.k8s == nil {
		return nil
	}
	return m.k8s
}

// nodeCheckInterval is how often the nodes still pending are checked while
// waiting for their bundles; a node is given up after two bad checks in a row.
var nodeCheckInterval = 20 * time.Second

// pressureConditions keep the agent off a node: the kubelet rejects pods
// there. MemoryPressure is not one of them: it only stops BestEffort pods,
// and the agent has requests and limits (Burstable), so a node short of
// memory, often the one being investigated, is still collected.
var pressureConditions = []v1.NodeConditionType{v1.NodeDiskPressure, v1.NodePIDPressure}

// daemonSetAutoTolerated are the taints the DaemonSet controller tolerates on
// every DaemonSet pod. The node conditions behind them are checked instead.
var daemonSetAutoTolerated = map[string]bool{
	v1.TaintNodeNotReady:       true,
	v1.TaintNodeUnreachable:    true,
	v1.TaintNodeDiskPressure:   true,
	v1.TaintNodeMemoryPressure: true,
	v1.TaintNodePIDPressure:    true,
	v1.TaintNodeUnschedulable:  true,
}

// nodeSkipReason says why no agent may run on node, or "" when one may.
// Cordoned (unschedulable) nodes that are Ready are collected: DaemonSet pods
// run there and the node is often the one being investigated.
func nodeSkipReason(node *v1.Node, tolerations []v1.Toleration) string {
	ready := false
	for _, c := range node.Status.Conditions {
		if c.Type == v1.NodeReady {
			if c.Status == v1.ConditionTrue {
				ready = true
			} else {
				return fmt.Sprintf("the node is not Ready (%s)", conditionText(c))
			}
		}
	}
	if !ready {
		return "the node has no Ready condition"
	}
	for _, c := range node.Status.Conditions {
		if c.Status != v1.ConditionTrue {
			continue
		}
		if c.Type == v1.NodeNetworkUnavailable {
			return "the node network is unavailable"
		}
		for _, p := range pressureConditions {
			if c.Type == p {
				return fmt.Sprintf("the node has %s", p)
			}
		}
	}
	for i := range node.Spec.Taints {
		taint := &node.Spec.Taints[i]
		if taint.Effect == v1.TaintEffectPreferNoSchedule || daemonSetAutoTolerated[taint.Key] {
			continue
		}
		if !toleratesTaint(tolerations, taint) {
			return fmt.Sprintf("the agent does not tolerate the taint %s", taint.ToString())
		}
	}
	return ""
}

func toleratesTaint(tolerations []v1.Toleration, taint *v1.Taint) bool {
	for _, t := range tolerations {
		if t.Effect != "" && t.Effect != taint.Effect {
			continue
		}
		switch t.Operator {
		case v1.TolerationOpExists:
			if t.Key == "" || t.Key == taint.Key {
				return true
			}
		case v1.TolerationOpEqual, "":
			if t.Key == taint.Key && t.Value == taint.Value {
				return true
			}
		}
	}
	return false
}

func conditionText(c v1.NodeCondition) string {
	s := string(c.Status)
	if c.Reason != "" {
		s += ", " + c.Reason
	}
	return s
}

// selectAgentNodes splits the nodes matching the agent node selector into
// the nodes an agent will run on and the reasons the others are skipped.
func selectAgentNodes(nodes []v1.Node, tolerations []v1.Toleration) (targets []string, skipped map[string]string) {
	skipped = map[string]string{}
	for i := range nodes {
		n := &nodes[i]
		if reason := nodeSkipReason(n, tolerations); reason != "" {
			skipped[n.Name] = reason
			continue
		}
		targets = append(targets, n.Name)
	}
	sort.Strings(targets)
	return targets, skipped
}

// agentNodeAffinity pins the DaemonSet to targets. A metadata.name field
// requirement takes exactly one value, so each node is its own term (terms
// are ORed).
func agentNodeAffinity(targets []string) *v1.Affinity {
	terms := make([]v1.NodeSelectorTerm, 0, len(targets))
	for _, n := range targets {
		terms = append(terms, v1.NodeSelectorTerm{MatchFields: []v1.NodeSelectorRequirement{{
			Key: "metadata.name", Operator: v1.NodeSelectorOpIn, Values: []string{n},
		}}})
	}
	return &v1.Affinity{NodeAffinity: &v1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &v1.NodeSelector{NodeSelectorTerms: terms},
	}}
}

// agentTargets lists the nodes the agent selector matches and records the
// ones that cannot be collected.
func (m *SupportBundleManager) agentTargets(selector map[string]string) ([]string, error) {
	list, err := m.nodeAPI().GetNodesListByLabels(labels.SelectorFromSet(selector).String())
	if err != nil {
		return nil, errors.Wrap(err, "cannot list the nodes")
	}
	targets, skipped := selectAgentNodes(list.Items, m.getTaintToleration())
	names := make([]string, 0, len(skipped))
	for n := range skipped {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		m.recordNodeError("Node %s was not collected: %s\n", n, skipped[n])
	}
	return targets, nil
}

// collectNodeBundles runs the agents and waits for their node bundles.
func (m *SupportBundleManager) collectNodeBundles() error {
	m.nodesLock.Lock()
	m.ch = make(chan struct{})
	m.done = false
	m.expectedNodes = nil
	m.allowedNodes = nil
	m.receivedNodes = map[string]bool{}
	m.nodesLock.Unlock()

	agents := &AgentDaemonSet{sbm: m}
	var targets []string
	if m.NodeTargeting {
		var err error
		targets, err = m.agentTargets(agents.agentNodeSelector())
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			m.recordNodeError("No node can run a collection agent, the bundle has no node data\n")
			return nil
		}
		// Before the DaemonSet exists: the first uploads arrive within seconds.
		m.expectNodes(targets, targets)
		agents.targets = targets
	}

	agentDaemonSet, err := agents.Create(m.ImageName, fmt.Sprintf("http://%s", net.JoinHostPort(m.ManagerPodIP, ManagerPort)))
	if m.NodeTargeting {
		// The DaemonSet is always removed when this phase ends, whatever
		// happened; agents on every node must not outlive the collection.
		defer func() {
			if cerr := agents.Cleanup(); cerr != nil {
				logrus.WithError(cerr).Warn("fail to cleanup agent daemonset")
			}
		}()
	}
	if err != nil {
		return err
	}

	if err := m.refreshNodes(agentDaemonSet, targets); err != nil {
		return err
	}
	if m.noExpectedNodes() {
		logrus.Info("No node bundle left to wait for")
	} else {
		m.waitNodesCompleted()
	}
	if m.NodeTargeting {
		return nil
	}
	// Clean up when everything is fine. If something went wrong, the
	// DaemonSet is kept for debugging; it is garbage-collected with the
	// manager pod.
	if err := agents.Cleanup(); err != nil {
		return errors.Wrap(err, "fail to cleanup agent daemonset")
	}
	return nil
}

// expectNodes sets the nodes whose bundles the phase waits for, and the
// nodes that may upload one. Bundles that arrived before are not waited for.
func (m *SupportBundleManager) expectNodes(expected, allowed []string) {
	m.nodesLock.Lock()
	defer m.nodesLock.Unlock()
	m.expectedNodes = make(map[string]string, len(expected))
	m.allowedNodes = make(map[string]bool, len(allowed))
	for _, n := range allowed {
		m.allowedNodes[n] = true
	}
	for _, n := range expected {
		if !m.receivedNodes[n] {
			m.expectedNodes[n] = ""
		}
	}
	logrus.Debugf("Expecting bundles from nodes: %v", expected)
	if len(m.expectedNodes) == 0 && !m.done && m.ch != nil {
		close(m.ch)
		m.done = true
	}
}

func (m *SupportBundleManager) noExpectedNodes() bool {
	m.nodesLock.Lock()
	defer m.nodesLock.Unlock()
	return len(m.expectedNodes) == 0
}

func (m *SupportBundleManager) pendingNodes() []string {
	m.nodesLock.Lock()
	defer m.nodesLock.Unlock()
	pending := make([]string, 0, len(m.expectedNodes))
	for node := range m.expectedNodes {
		pending = append(pending, node)
	}
	sort.Strings(pending)
	return pending
}

// completeNode marks the bundle of node as received.
func (m *SupportBundleManager) completeNode(node string) {
	m.nodesLock.Lock()
	defer m.nodesLock.Unlock()
	if m.receivedNodes != nil {
		m.receivedNodes[node] = true
	}
	if m.expectedNodes == nil {
		// before the expected nodes are known (default node selection)
		logrus.Debugf("Received the bundle of node %s early", node)
		return
	}
	if _, ok := m.expectedNodes[node]; !ok {
		logrus.Warnf("Complete an unknown node %s", node)
		return
	}
	logrus.Debugf("Complete node %s", node)
	m.finishNodeLocked(node)
}

// giveUpNode stops waiting for node and records why. A bundle the node
// uploads later is still kept.
func (m *SupportBundleManager) giveUpNode(node, format string, args ...interface{}) {
	m.nodesLock.Lock()
	_, ok := m.expectedNodes[node]
	if ok {
		m.finishNodeLocked(node)
	}
	m.nodesLock.Unlock()
	if ok {
		m.recordNodeError(format, args...)
	}
}

func (m *SupportBundleManager) finishNodeLocked(node string) {
	delete(m.expectedNodes, node)
	if len(m.expectedNodes) == 0 && !m.done && m.ch != nil {
		logrus.Debugf("All nodes are completed")
		close(m.ch)
		m.done = true
	}
}

// refreshNodes waits for the agent pods. With targets (--node-targeting) it
// stops waiting for the nodes whose agent was not scheduled or that stopped
// being Ready meanwhile. Without, it expects the bundles of the nodes with a
// scheduled agent that are Ready and whose network is available.
func (m *SupportBundleManager) refreshNodes(agentDaemonSet *appsv1.DaemonSet, targets []string) error {
	podList, missing, err := m.getAgentPodsCreatedBy(agentDaemonSet, targets)
	if err != nil {
		return err
	}
	if targets == nil {
		return m.expectReadyAgentNodes(podList, missing)
	}
	for _, node := range missing {
		m.giveUpNode(node, "Agent pod for node %s was not scheduled in time, the bundle has no data from this node\n", node)
	}
	for _, pod := range podList.Items {
		node, err := m.nodeAPI().GetNodeBy(pod.Spec.NodeName)
		if err != nil && !apierrors.IsNotFound(err) {
			logrus.WithError(err).Warnf("Cannot get node %s", pod.Spec.NodeName)
			continue
		}
		if problem := agentNodeProblem(node, &pod); problem != "" {
			m.giveUpNode(pod.Spec.NodeName, "Node %s was not collected: %s\n", pod.Spec.NodeName, problem)
		}
	}
	return nil
}

// expectReadyAgentNodes expects the bundles of the nodes running an agent
// that are Ready and whose network is available; every node with an agent
// may upload.
func (m *SupportBundleManager) expectReadyAgentNodes(podList *v1.PodList, missing []string) error {
	for _, node := range missing {
		m.recordNodeError("Agent pod for node %s was not scheduled in time, the bundle has no data from this node\n", node)
	}
	var expected, allowed []string
	for _, pod := range podList.Items {
		name := pod.Spec.NodeName
		allowed = append(allowed, name)
		node, err := m.nodeAPI().GetNodeBy(name)
		if err != nil {
			return err
		}
		if problem := nodeNotCollectable(node); problem != "" {
			m.recordNodeError("Node %s was not collected: %s\n", name, problem)
			continue
		}
		expected = append(expected, name)
	}
	if len(allowed) == 0 {
		return errors.New("no nodes are found")
	}
	m.expectNodes(expected, allowed)
	return nil
}

// nodeNotCollectable says why the bundle of node is not waited for by
// default: the node is not Ready or its network is unavailable.
func nodeNotCollectable(node *v1.Node) string {
	for _, c := range node.Status.Conditions {
		switch c.Type {
		case v1.NodeReady:
			if c.Status != v1.ConditionTrue {
				return fmt.Sprintf("the node is not Ready (%s)", conditionText(c))
			}
		case v1.NodeNetworkUnavailable:
			if c.Status == v1.ConditionTrue {
				return "the node network is unavailable"
			}
		}
	}
	return ""
}

// getAgentPodsCreatedBy waits until the agent pods are scheduled: on every
// target node, or without targets, as many as the DaemonSet wants. After
// PodCreationTimeout it returns the pods that did schedule, plus the nodes
// still without one (e.g. a node full of VMs), so the collection continues
// with what it has instead of failing.
func (m *SupportBundleManager) getAgentPodsCreatedBy(daemonSet *appsv1.DaemonSet, targets []string) (*v1.PodList, []string, error) {
	startTime := time.Now()
	ticker := time.NewTicker(types.PodCreationWaitInterval)
	defer ticker.Stop()
	var lastEventCheck time.Time
	api := m.nodeAPI()

	for range ticker.C {
		logrus.Debug("Waiting for the agent DaemonSet pods to be scheduled")

		pods, err := api.GetPodsListByLabels(m.PodNamespace, fmt.Sprintf("app=%s", types.SupportBundleAgent))
		if err != nil {
			return nil, nil, err
		}
		scheduled, unscheduled := splitAgentPods(pods.Items, daemonSet.Name)
		var missing []string
		if targets != nil {
			missing = nodesWithoutPod(targets, scheduled)
			if len(missing) == 0 {
				return &v1.PodList{Items: scheduled}, nil, nil
			}
		} else {
			missing = unscheduled
			ds, err := api.GetDaemonSetBy(daemonSet.Namespace, daemonSet.Name)
			if err != nil {
				return nil, nil, err
			}
			if len(scheduled) != 0 && len(scheduled) == int(ds.Status.DesiredNumberScheduled) {
				return &v1.PodList{Items: scheduled}, nil, nil
			}
		}

		// No pod at all: the DaemonSet controller may be refusing to create
		// them (Pod Security admission, quota, webhook). Fail early with
		// the reason instead of waiting for the full timeout.
		elapsed := time.Since(startTime)
		if len(scheduled) == 0 && len(unscheduled) == 0 {
			timedOut := elapsed > types.PodCreationTimeout
			if timedOut || (elapsed > agentFailedCreateGrace && time.Since(lastEventCheck) >= 10*time.Second) {
				lastEventCheck = time.Now()
				desired := int32(len(targets))
				if ds, err := api.GetDaemonSetBy(daemonSet.Namespace, daemonSet.Name); err == nil {
					desired = ds.Status.DesiredNumberScheduled
				}
				events, evErr := api.GetEventsFor(daemonSet.Namespace, "DaemonSet", daemonSet.Name)
				if msg, failed := noAgentPodsMessage(events, evErr, desired); failed || timedOut {
					return nil, nil, errors.New(msg)
				}
			}
		}

		if elapsed > types.PodCreationTimeout {
			logrus.Warnf("timed out (%s) waiting for the agent DaemonSet pods to be scheduled; continuing with %d scheduled pods",
				types.PodCreationTimeout, len(scheduled))
			return &v1.PodList{Items: scheduled}, missing, nil
		}
	}

	return nil, nil, fmt.Errorf("unexpected error: stopped waiting for the agent DaemonSet pods")
}

// nodesWithoutPod returns the targets without a scheduled pod.
func nodesWithoutPod(targets []string, scheduled []v1.Pod) []string {
	has := make(map[string]bool, len(scheduled))
	for _, p := range scheduled {
		has[p.Spec.NodeName] = true
	}
	var missing []string
	for _, n := range targets {
		if !has[n] {
			missing = append(missing, n)
		}
	}
	return missing
}

// agentNodeProblem says why the bundle of a node will not arrive, or "".
// node is nil when the node was deleted, pod is nil when its agent pod is
// gone.
func agentNodeProblem(node *v1.Node, pod *v1.Pod) string {
	if node == nil {
		return "the node was deleted"
	}
	for _, c := range node.Status.Conditions {
		if c.Type == v1.NodeReady && c.Status != v1.ConditionTrue {
			return fmt.Sprintf("the node stopped being Ready (%s)", conditionText(c))
		}
	}
	if pod == nil {
		return "its agent pod is gone (evicted or deleted)"
	}
	if pod.DeletionTimestamp != nil {
		return "its agent pod is being deleted"
	}
	if pod.Status.Phase == v1.PodFailed {
		reason := strings.TrimSpace(pod.Status.Reason + ": " + pod.Status.Message)
		return "its agent pod failed (" + strings.Trim(reason, ": ") + ")"
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "CrashLoopBackOff":
				return fmt.Sprintf("its agent cannot start (%s)", w.Reason)
			}
		}
	}
	return ""
}

// pendingNodeProblems checks the nodes still pending and their agent pods.
func (m *SupportBundleManager) pendingNodeProblems(pending []string, dsName string) map[string]string {
	api := m.nodeAPI()
	if api == nil || len(pending) == 0 {
		return nil
	}
	pods, err := api.GetPodsListByLabels(m.PodNamespace, fmt.Sprintf("app=%s", types.SupportBundleAgent))
	if err != nil {
		logrus.WithError(err).Warn("Cannot list the agent pods")
		return nil
	}
	scheduled, _ := splitAgentPods(pods.Items, dsName)
	podOf := map[string]*v1.Pod{}
	for i := range scheduled {
		podOf[scheduled[i].Spec.NodeName] = &scheduled[i]
	}
	problems := map[string]string{}
	for _, name := range pending {
		node, err := api.GetNodeBy(name)
		if err != nil {
			if !apierrors.IsNotFound(err) {
				logrus.WithError(err).Warnf("Cannot get node %s", name)
				continue
			}
			node = nil
		}
		if p := agentNodeProblem(node, podOf[name]); p != "" {
			problems[name] = p
		}
	}
	return problems
}

func (m *SupportBundleManager) timeout() <-chan time.Time {
	if m.NodeTimeout == 0 {
		return time.After(30 * time.Minute) // default time out
	}
	return time.After(m.NodeTimeout)
}

// waitNodesCompleted waits for the pending node bundles until the node
// timeout. With --node-targeting, a node that goes NotReady, or whose agent
// pod fails or disappears, is given up after two checks in a row instead of
// holding the run until the timeout.
func (m *SupportBundleManager) waitNodesCompleted() {
	timeout := m.timeout()
	ticker := time.NewTicker(nodeCheckInterval)
	defer ticker.Stop()
	var tick <-chan time.Time
	if m.NodeTargeting {
		tick = ticker.C
	}
	dsName := (&AgentDaemonSet{sbm: m}).getDaemonSetName()
	check := m.checkPendingNodes
	if check == nil {
		check = func(pending []string) map[string]string { return m.pendingNodeProblems(pending, dsName) }
	}
	strikes := map[string]int{}

	for {
		select {
		case <-m.ch:
			logrus.Info("All node bundles are received.")
			return
		case <-m.stopped():
			logrus.Info("Stopped while waiting for node bundles.")
			return
		case <-timeout:
			logrus.Info("Some nodes are timeout, not all node bundles are received.")
			for _, node := range m.pendingNodes() {
				m.giveUpNode(node, "Collection timed out for node: %s\n", node)
			}
			return
		case <-tick:
			problems := check(m.pendingNodes())
			for node := range strikes {
				if _, ok := problems[node]; !ok {
					delete(strikes, node)
				}
			}
			for node, problem := range problems {
				strikes[node]++
				if strikes[node] >= 2 {
					m.giveUpNode(node, "Node %s was not collected: %s\n", node, problem)
				}
			}
		}
	}
}
