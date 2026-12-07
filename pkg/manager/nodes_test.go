package manager

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/rest"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
	"github.com/rancher/support-bundle-kit/pkg/types"

	"path/filepath"
)

func testNode(name string, ready corev1.ConditionStatus, extra ...corev1.NodeCondition) corev1.Node {
	return corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/os": "linux"}},
		Status: corev1.NodeStatus{Conditions: append([]corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: ready, Reason: "R"},
		}, extra...)},
	}
}

func nodeErrors(m *SupportBundleManager) []string {
	m.status.RLock()
	defer m.status.RUnlock()
	return append([]string(nil), m.status.NodeErrors...)
}

func TestSelectAgentNodes(t *testing.T) {
	tainted := testNode("cp-tainted", corev1.ConditionTrue)
	tainted.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}
	cordoned := testNode("cordoned", corev1.ConditionTrue)
	cordoned.Spec.Unschedulable = true
	cordoned.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule}}
	dead := testNode("dead", corev1.ConditionUnknown)
	dead.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoExecute}}
	nodes := []corev1.Node{
		testNode("ready", corev1.ConditionTrue),
		dead,
		testNode("full-disk", corev1.ConditionTrue, corev1.NodeCondition{Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue}),
		testNode("low-mem", corev1.ConditionTrue, corev1.NodeCondition{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue}),
		testNode("no-net", corev1.ConditionTrue, corev1.NodeCondition{Type: corev1.NodeNetworkUnavailable, Status: corev1.ConditionTrue}),
		testNode("pressure-cleared", corev1.ConditionTrue, corev1.NodeCondition{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse}),
		cordoned,
		tainted,
	}

	targets, skipped := selectAgentNodes(nodes, nil)
	// MemoryPressure only stops BestEffort pods; the agent has requests
	assert.Equal(t, []string{"cordoned", "low-mem", "pressure-cleared", "ready"}, targets)
	assert.Contains(t, skipped["dead"], "not Ready (Unknown, R)")
	assert.Contains(t, skipped["full-disk"], "DiskPressure")
	assert.NotContains(t, skipped, "low-mem")
	assert.Contains(t, skipped["no-net"], "network")
	assert.Contains(t, skipped["cp-tainted"], "node-role.kubernetes.io/control-plane:NoSchedule")

	// the extension's ":" toleration tolerates every taint, but a dead node
	// is still skipped
	all, err := parseToleration(":")
	require.NoError(t, err)
	targets, skipped = selectAgentNodes(nodes, []corev1.Toleration{*all})
	assert.Equal(t, []string{"cordoned", "cp-tainted", "low-mem", "pressure-cleared", "ready"}, targets)
	assert.Contains(t, skipped, "dead")
}

func TestAgentNodeAffinityOneTermPerNode(t *testing.T) {
	aff := agentNodeAffinity([]string{"a", "b"})
	terms := aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	require.Len(t, terms, 2)
	for i, n := range []string{"a", "b"} {
		require.Len(t, terms[i].MatchFields, 1)
		f := terms[i].MatchFields[0]
		assert.Equal(t, "metadata.name", f.Key)
		assert.Equal(t, corev1.NodeSelectorOpIn, f.Operator)
		assert.Equal(t, []string{n}, f.Values, "a metadata.name field requirement takes exactly one value")
	}
	// daemonPodTargetNode reads back what the DaemonSet controller pins
	pod := corev1.Pod{Spec: corev1.PodSpec{Affinity: agentNodeAffinity([]string{"x"})}}
	assert.Equal(t, "x", daemonPodTargetNode(&pod))
}

func TestBuildDaemonSetTargets(t *testing.T) {
	m := &SupportBundleManager{BundleName: "b", PodNamespace: "ns", NodeTargeting: true}
	ds := (&AgentDaemonSet{sbm: m, targets: []string{"n1", "n2"}}).buildDaemonSet("img", "http://x", nil)
	affinity := ds.Spec.Template.Spec.Affinity
	require.NotNil(t, affinity)
	assert.Len(t, affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms, 2)

	// no targets: no affinity
	ds = (&AgentDaemonSet{sbm: m}).buildDaemonSet("img", "http://x", nil)
	assert.Nil(t, ds.Spec.Template.Spec.Affinity)
}

// Agents on fast nodes upload within a second of starting. An upload that
// arrives before the expected nodes are set must not end the phase, and is
// not waited for again.
func TestEarlyUploadDoesNotEndTheNodePhase(t *testing.T) {
	m := &SupportBundleManager{OutputDir: t.TempDir(), ch: make(chan struct{}), receivedNodes: map[string]bool{}}
	m.completeNode("fast") // before the targets are known
	select {
	case <-m.ch:
		t.Fatal("an upload before the targets are known ended the phase")
	default:
	}

	m.expectNodes([]string{"fast", "slow"}, []string{"fast", "slow"})
	assert.True(t, m.nodeAllowed("fast"))
	assert.False(t, m.nodeAllowed("stranger"))
	assert.Equal(t, []string{"slow"}, m.pendingNodes(), "the early bundle counts")
	m.completeNode("fast")
	select {
	case <-m.ch:
		t.Fatal("the phase ended with a node still pending")
	default:
	}
	m.completeNode("slow")
	select {
	case <-m.ch:
	default:
		t.Fatal("the phase did not end when every node completed")
	}
	m.completeNode("slow") // a repeat upload must not close twice
}

func TestAgentNodeProblem(t *testing.T) {
	ready := testNode("n", corev1.ConditionTrue)
	notReady := testNode("n", corev1.ConditionUnknown)
	running := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	evicted := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "ephemeral storage"}}
	pulling := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
	}}}}
	creating := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}},
	}}}}

	assert.Equal(t, "", agentNodeProblem(&ready, running))
	assert.Equal(t, "", agentNodeProblem(&ready, creating))
	assert.Contains(t, agentNodeProblem(&notReady, running), "stopped being Ready")
	assert.Contains(t, agentNodeProblem(nil, nil), "deleted")
	assert.Contains(t, agentNodeProblem(&ready, nil), "gone")
	assert.Contains(t, agentNodeProblem(&ready, evicted), "Evicted: ephemeral storage")
	assert.Contains(t, agentNodeProblem(&ready, pulling), "ImagePullBackOff")
}

func TestWaitNodesCompletedGivesUpABadNodeBeforeTheTimeout(t *testing.T) {
	defer func(d time.Duration) { nodeCheckInterval = d }(nodeCheckInterval)
	nodeCheckInterval = 5 * time.Millisecond

	m := &SupportBundleManager{OutputDir: t.TempDir(), NodeTimeout: time.Minute, ch: make(chan struct{}), NodeTargeting: true}
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))
	m.expectNodes([]string{"dead", "good"}, []string{"dead", "good"})
	checks := 0
	m.checkPendingNodes = func(pending []string) map[string]string {
		checks++
		if checks == 2 {
			// a flapping node is not given up on a single bad check
			return map[string]string{"good": "blip"}
		}
		if checks == 4 {
			m.completeNode("good")
		}
		for _, n := range pending {
			if n == "dead" {
				return map[string]string{"dead": "the node stopped being Ready (Unknown, NodeStatusUnknown)"}
			}
		}
		return nil
	}
	start := time.Now()
	m.waitNodesCompleted()
	assert.Less(t, time.Since(start), 10*time.Second)
	errs := nodeErrors(m)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], "Node dead was not collected: the node stopped being Ready")
}

// fakeNodeAPI is a minimal API server: nodes, agent pods, the DaemonSet and
// its events. Creating the DaemonSet schedules one agent pod per node named
// in its affinity and lets the agent of the first node upload at once.
// completeWhenExpected uploads the nodes' bundles once the manager has seen
// the agent pods and waits for them (the usual order; an upload before that
// is the other case the tests cover).
func completeWhenExpected(m *SupportBundleManager, nodes ...string) {
	deadline := time.Now().Add(15 * time.Second)
	for _, n := range nodes {
		for !slices.Contains(m.pendingNodes(), n) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		m.completeNode(n)
	}
}

type fakeNodeAPI struct {
	mu       sync.Mutex
	conflict int // POSTs of the DaemonSet answered with AlreadyExists
	nodes    []corev1.Node
	pods     []corev1.Pod
	ds       *appsv1.DaemonSet
	deleted  bool
	onCreate func(targets []string)
}

func (f *fakeNodeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	enc := json.NewEncoder(w)
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/nodes":
		sel, _ := labels.Parse(r.URL.Query().Get("labelSelector"))
		list := corev1.NodeList{TypeMeta: metav1.TypeMeta{Kind: "NodeList", APIVersion: "v1"}}
		for _, n := range f.nodes {
			if sel.Matches(labels.Set(n.Labels)) {
				list.Items = append(list.Items, n)
			}
		}
		_ = enc.Encode(list)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/nodes/"):
		name := strings.TrimPrefix(path, "/api/v1/nodes/")
		for _, n := range f.nodes {
			if n.Name == name {
				_ = enc.Encode(n)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_ = enc.Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/pods"):
		sel, _ := labels.Parse(r.URL.Query().Get("labelSelector"))
		list := corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"}}
		for _, p := range f.pods {
			if sel.Matches(labels.Set(p.Labels)) {
				list.Items = append(list.Items, p)
			}
		}
		_ = enc.Encode(list)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/daemonsets"):
		if f.conflict > 0 {
			f.conflict--
			w.WriteHeader(http.StatusConflict)
			_ = enc.Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonAlreadyExists, Code: 409})
			return
		}
		b, _ := io.ReadAll(r.Body)
		ds := &appsv1.DaemonSet{}
		_ = json.Unmarshal(b, ds)
		f.ds = ds
		var targets []string
		if aff := ds.Spec.Template.Spec.Affinity; aff != nil {
			for _, term := range aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
				targets = append(targets, term.MatchFields[0].Values[0])
			}
		} else {
			// no affinity: every node matching the node selector
			sel := labels.SelectorFromSet(ds.Spec.Template.Spec.NodeSelector)
			for _, n := range f.nodes {
				if sel.Matches(labels.Set(n.Labels)) {
					targets = append(targets, n.Name)
				}
			}
		}
		ds.Status.DesiredNumberScheduled = int32(len(targets))
		for _, n := range targets {
			f.pods = append(f.pods, corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: ds.Name + "-" + n, Labels: ds.Spec.Template.Labels,
					OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: ds.Name}}},
				Spec:   corev1.PodSpec{NodeName: n},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			})
		}
		if f.onCreate != nil {
			f.onCreate(targets)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(b)
	case r.Method == http.MethodGet && strings.Contains(path, "/daemonsets/"):
		_ = enc.Encode(f.ds)
	case r.Method == http.MethodDelete && strings.Contains(path, "/daemonsets/"):
		f.deleted = true
		_ = enc.Encode(metav1.Status{Status: "Success"})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/events"):
		_ = enc.Encode(corev1.EventList{TypeMeta: metav1.TypeMeta{Kind: "EventList", APIVersion: "v1"}})
	default:
		http.NotFound(w, r)
	}
}

// By default the agents run on every node matching the node selector, the
// bundles of the Ready nodes are waited for (also one that arrives before the
// agent pods were seen), the others are recorded, and the DaemonSet is
// removed at the end.
func TestCollectNodeBundlesDefault(t *testing.T) {
	api := &fakeNodeAPI{nodes: []corev1.Node{
		testNode("node-cp1", corev1.ConditionTrue),
		testNode("node-wk1", corev1.ConditionUnknown),
		testNode("node-wk2", corev1.ConditionTrue),
	}, pods: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "mgr", UID: "u1",
		Labels: map[string]string{"app": types.SupportBundleManager, types.SupportBundleLabelKey: "run"}}}}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	k8s, err := client.NewKubernetesClient(context.Background(), &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)

	m := &SupportBundleManager{BundleName: "run", PodNamespace: "ns", ImagePullPolicy: "IfNotPresent",
		NodeTimeout: time.Minute, OutputDir: t.TempDir(), k8s: k8s}
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))

	var created []string
	api.onCreate = func(targets []string) {
		created = targets
		m.completeNode("node-cp1") // uploads before refreshNodes runs
		go completeWhenExpected(m, "node-wk2")
	}
	done := make(chan error, 1)
	go func() { done <- m.collectNodeBundles() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("node phase did not finish")
	}

	assert.Equal(t, []string{"node-cp1", "node-wk1", "node-wk2"}, created, "an agent on every node")
	api.mu.Lock()
	assert.Nil(t, api.ds.Spec.Template.Spec.Affinity)
	assert.True(t, api.deleted, "the DaemonSet is removed")
	api.mu.Unlock()
	assert.True(t, m.noExpectedNodes())
	assert.True(t, m.nodeAllowed("node-wk1"), "every node with an agent may upload")
	assert.False(t, m.nodeAllowed("other"))
	errs := nodeErrors(m)
	require.Len(t, errs, 1, "%v", errs)
	assert.Contains(t, errs[0], "Node node-wk1 was not collected: the node is not Ready")
}

// With --node-targeting: a dead node, a node with disk pressure, healthy
// nodes, and an agent that uploads before the manager has looked at the
// agent pods. Every healthy node is waited for, no agent goes to the dead
// node, and the skipped nodes are in NodeErrors with the reason.
func TestCollectNodeBundlesTargetsReadyNodesAndSurvivesEarlyUpload(t *testing.T) {
	dead := testNode("node-wk1", corev1.ConditionUnknown)
	dead.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoExecute}}
	windows := testNode("win", corev1.ConditionTrue)
	windows.Labels["kubernetes.io/os"] = "windows"
	api := &fakeNodeAPI{nodes: []corev1.Node{
		testNode("node-cp1", corev1.ConditionTrue),
		testNode("node-wk2", corev1.ConditionTrue),
		testNode("node-wk3", corev1.ConditionTrue),
		dead,
		testNode("full", corev1.ConditionTrue, corev1.NodeCondition{Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue}),
		windows,
	}, pods: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "mgr", UID: "u1",
		Labels: map[string]string{"app": types.SupportBundleManager, types.SupportBundleLabelKey: "run"}}}}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	k8s, err := client.NewKubernetesClient(context.Background(), &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)

	m := &SupportBundleManager{BundleName: "run", PodNamespace: "ns", ImagePullPolicy: "IfNotPresent",
		TaintToleration: ":", NodeTimeout: time.Minute, OutputDir: t.TempDir(), k8s: k8s, NodeTargeting: true}
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))

	var created []string
	api.onCreate = func(targets []string) {
		created = targets
		m.completeNode(targets[0]) // uploads before refreshNodes runs
		go completeWhenExpected(m, targets[1:]...)
	}

	done := make(chan error, 1)
	go func() { done <- m.collectNodeBundles() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("node phase did not finish")
	}

	assert.Equal(t, []string{"node-cp1", "node-wk2", "node-wk3"}, created, "no agent for the dead, full or Windows node")
	assert.True(t, m.noExpectedNodes())
	api.mu.Lock()
	assert.True(t, api.deleted, "the DaemonSet is removed")
	api.mu.Unlock()
	errs := nodeErrors(m)
	require.Len(t, errs, 2, "%v", errs)
	assert.Contains(t, errs[0], "Node full was not collected: the node has DiskPressure")
	assert.Contains(t, errs[1], "Node node-wk1 was not collected: the node is not Ready")
}

func TestCollectNodeBundlesWithNoCollectableNode(t *testing.T) {
	api := &fakeNodeAPI{nodes: []corev1.Node{testNode("dead", corev1.ConditionFalse)}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	k8s, err := client.NewKubernetesClient(context.Background(), &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	m := &SupportBundleManager{BundleName: "run", PodNamespace: "ns", OutputDir: t.TempDir(), k8s: k8s, NodeTargeting: true}
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))

	require.NoError(t, m.collectNodeBundles())
	assert.Nil(t, api.ds, "no DaemonSet without a target node")
	errs := nodeErrors(m)
	require.Len(t, errs, 2)
	assert.Contains(t, errs[0], "Node dead was not collected")
	assert.Contains(t, errs[1], "No node can run a collection agent")
}

// A DaemonSet left by an earlier (evicted) manager pod of the same run is
// replaced, not taken as a failure that ends the phase without node data.
func TestCreateReplacesTheDaemonSetOfAnEarlierManagerPod(t *testing.T) {
	defer func(d time.Duration) { daemonSetReplaceInterval = d }(daemonSetReplaceInterval)
	daemonSetReplaceInterval = time.Millisecond
	api := &fakeNodeAPI{conflict: 2, pods: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "mgr", UID: "u1",
		Labels: map[string]string{"app": types.SupportBundleManager, types.SupportBundleLabelKey: "run"}}}}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	k8s, err := client.NewKubernetesClient(context.Background(), &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	m := &SupportBundleManager{BundleName: "run", PodNamespace: "ns", k8s: k8s}
	ds, err := (&AgentDaemonSet{sbm: m, targets: []string{"n1"}}).Create("img", "http://x")
	require.NoError(t, err)
	assert.Equal(t, "supportbundle-agent-run", ds.Name)
	api.mu.Lock()
	defer api.mu.Unlock()
	assert.True(t, api.deleted, "the earlier DaemonSet was deleted")
	assert.Equal(t, 0, api.conflict)
}

func TestNoExpectedNodes(t *testing.T) {
	m := &SupportBundleManager{}
	assert.True(t, m.noExpectedNodes())
	m.expectedNodes = map[string]string{"n1": ""}
	assert.False(t, m.noExpectedNodes())
}

func agentPod(name, ds, node, target string) corev1.Pod {
	p := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: ds}}},
		Spec:       corev1.PodSpec{NodeName: node},
	}
	if target != "" {
		p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{target}}},
			}}},
		}}
	}
	return p
}

func TestSplitAgentPodsKeepsScheduledAndNamesMissingNodes(t *testing.T) {
	pods := []corev1.Pod{
		agentPod("a", "ds", "node-a", "node-a"),
		agentPod("b", "ds", "", "node-full-of-vms"),
		agentPod("c", "ds", "node-c", ""),
		agentPod("other-run", "other-ds", "node-a", ""),
		{ObjectMeta: metav1.ObjectMeta{Name: "no-owner"}},
	}
	scheduled, missing := splitAgentPods(pods, "ds")
	require.Len(t, scheduled, 2)
	assert.Equal(t, "a", scheduled[0].Name)
	assert.Equal(t, "c", scheduled[1].Name)
	assert.Equal(t, []string{"node-full-of-vms"}, missing, "pods of other runs are ignored, not an error")
}

func TestNodeErrorsGoToTheBundleErrorLog(t *testing.T) {
	m := &SupportBundleManager{OutputDir: t.TempDir()}
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))
	m.recordNodeError("Agent pod for node %s was not scheduled\n", "node-x")
	m.recordNodeError("Collection timed out for node: %s\n", "node-y")
	b, err := os.ReadFile(filepath.Join(m.getWorkingDir(), "bundleGenerationError.log"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "node-x")
	assert.Contains(t, string(b), "node-y")
}

func TestWaitNodesCompletedRecordsTimedOutNodes(t *testing.T) {
	m := &SupportBundleManager{OutputDir: t.TempDir(), NodeTimeout: 10 * time.Millisecond,
		ch: make(chan struct{}), expectedNodes: map[string]string{"slow-node": ""}}
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))
	m.waitNodesCompleted()
	b, err := os.ReadFile(filepath.Join(m.getWorkingDir(), "bundleGenerationError.log"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "slow-node")
}
