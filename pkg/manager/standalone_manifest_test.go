package manager

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
	"github.com/rancher/support-bundle-kit/pkg/types"
)

// manifestDocs parses a multi-document manifest into kind -> raw documents.
func manifestDocs(t *testing.T, manifest string) map[string][]string {
	t.Helper()
	docs := map[string][]string{}
	for _, d := range strings.Split(manifest, "\n---\n") {
		var meta metav1.TypeMeta
		require.NoError(t, yaml.Unmarshal([]byte(d), &meta), d)
		docs[meta.Kind] = append(docs[meta.Kind], d)
	}
	return docs
}

func readStandaloneManifest(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "standalone", "standalone.yaml"))
	require.NoError(t, err)
	return string(b)
}

func manifestJob(t *testing.T, manifest string) *batchv1.Job {
	t.Helper()
	docs := manifestDocs(t, manifest)
	require.Len(t, docs["Job"], 1)
	job := &batchv1.Job{}
	require.NoError(t, yaml.Unmarshal([]byte(docs["Job"][0]), job))
	return job
}

func manifestClusterRole(t *testing.T, manifest string) *rbacv1.ClusterRole {
	t.Helper()
	docs := manifestDocs(t, manifest)
	require.Len(t, docs["ClusterRole"], 1)
	role := &rbacv1.ClusterRole{}
	require.NoError(t, yaml.Unmarshal([]byte(docs["ClusterRole"][0]), role))
	return role
}

func envValue(c corev1.Container, name string) string {
	for _, e := range c.Env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

// agentOwnerSelector is the selector AgentDaemonSet.Create uses to find the
// manager pod it sets as the DaemonSet owner.
func agentOwnerSelector(bundleName string) labels.Selector {
	sel, err := labels.Parse("app=" + types.SupportBundleManager + "," + types.SupportBundleLabelKey + "=" + bundleName)
	if err != nil {
		panic(err)
	}
	return sel
}

// The manager only starts the node agents after it found its own pod by the
// labels app=support-bundle-manager,rancher/supportbundle=<bundle name>
// (AgentDaemonSet.Create). The standalone Job's pod template must carry them,
// or the run has no node data.
func TestStandaloneManagerPodMatchesAgentOwnerSelector(t *testing.T) {
	job := manifestJob(t, readStandaloneManifest(t))
	bundleName := envValue(job.Spec.Template.Spec.Containers[0], "SUPPORT_BUNDLE_NAME")
	require.NotEmpty(t, bundleName)
	podLabels := labels.Set(job.Spec.Template.Labels)
	assert.True(t, agentOwnerSelector(bundleName).Matches(podLabels),
		"manager pod labels %v must match %q, or no agent DaemonSet is created", podLabels, agentOwnerSelector(bundleName))
}

// Same check on the manifest the script actually applies (renamed per run).
func TestCollectStandaloneAppliedJobMatchesAgentOwnerSelector(t *testing.T) {
	state, out, _, err := runStandalone(t, "")
	require.NoError(t, err, out)
	b, err := os.ReadFile(filepath.Join(state, "manifest.yaml"))
	require.NoError(t, err)
	job := manifestJob(t, string(b))
	bundleName := envValue(job.Spec.Template.Spec.Containers[0], "SUPPORT_BUNDLE_NAME")
	require.True(t, strings.HasPrefix(bundleName, "sbk-"), bundleName)
	assert.True(t, agentOwnerSelector(bundleName).Matches(labels.Set(job.Spec.Template.Labels)),
		"applied manager pod labels %v", job.Spec.Template.Labels)
}

// fakePodAPI serves pod lists (honouring labelSelector) and DaemonSet
// creation for one namespace.
type fakePodAPI struct {
	mu      sync.Mutex
	pods    []corev1.Pod
	created []string
}

func (f *fakePodAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
		sel, err := labels.Parse(r.URL.Query().Get("labelSelector"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		list := corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"}}
		for _, p := range f.pods {
			if sel.Matches(labels.Set(p.Labels)) {
				list.Items = append(list.Items, p)
			}
		}
		_ = json.NewEncoder(w).Encode(list)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/daemonsets"):
		b, _ := io.ReadAll(r.Body)
		var ds map[string]interface{}
		_ = json.Unmarshal(b, &ds)
		md, _ := ds["metadata"].(map[string]interface{})
		f.created = append(f.created, md["name"].(string))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(b)
	default:
		http.NotFound(w, r)
	}
}

// A pod labelled exactly like the standalone Job's pod template is found by
// AgentDaemonSet.Create.
func TestAgentDaemonSetCreatedForStandaloneManagerPod(t *testing.T) {
	job := manifestJob(t, readStandaloneManifest(t))
	bundleName := envValue(job.Spec.Template.Spec.Containers[0], "SUPPORT_BUNDLE_NAME")

	api := &fakePodAPI{pods: []corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{Name: bundleName + "-abcde", Namespace: "sbk-standalone",
			Labels: job.Spec.Template.Labels, UID: "uid-1"},
	}}}
	srv := httptest.NewServer(api)
	defer srv.Close()

	k8s, err := client.NewKubernetesClient(context.Background(), &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	m := &SupportBundleManager{BundleName: bundleName, PodNamespace: "sbk-standalone", ImagePullPolicy: "IfNotPresent", k8s: k8s}
	_, err = (&AgentDaemonSet{sbm: m}).Create("img", "http://10.0.0.1:8080")
	require.NoError(t, err, "the standalone manager must be able to start its node agents")
	assert.Equal(t, []string{"supportbundle-agent-" + bundleName}, api.created)
}

// A pod with the manager labels is found and the DaemonSet is created.
func TestAgentDaemonSetCreatedForLabelledManagerPod(t *testing.T) {
	api := &fakePodAPI{pods: []corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "other-run", Namespace: "ns",
			Labels: map[string]string{"app": types.SupportBundleManager, types.SupportBundleLabelKey: "other"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "mgr", Namespace: "ns", UID: "uid-1",
			Labels: map[string]string{"app": types.SupportBundleManager, types.SupportBundleLabelKey: "run-1"}}},
	}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	k8s, err := client.NewKubernetesClient(context.Background(), &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	m := &SupportBundleManager{BundleName: "run-1", PodNamespace: "ns", ImagePullPolicy: "IfNotPresent", k8s: k8s}
	ds, err := (&AgentDaemonSet{sbm: m}).Create("img", "http://10.0.0.1:8080")
	require.NoError(t, err)
	assert.Equal(t, []string{"supportbundle-agent-run-1"}, api.created)
	require.Len(t, ds.OwnerReferences, 1)
	assert.Equal(t, "mgr", ds.OwnerReferences[0].Name)

	// and without a labelled pod the error is explicit
	api.pods = nil
	_, err = (&AgentDaemonSet{sbm: m}).Create("img", "http://10.0.0.1:8080")
	assert.ErrorContains(t, err, "no support bundle manager pod found")
}

// credentialExclusions are the types that hold credentials: the core Secrets
// (always excluded) and the Rancher types of --exclude-rancher-credentials.
func credentialExclusions() []schema.GroupResource {
	return append(append([]schema.GroupResource{}, DefaultExcludeResources...), RancherCredentialResources...)
}

func ruleCovers(rule rbacv1.PolicyRule, gr schema.GroupResource) bool {
	groupOK, resOK, readOK := false, false, false
	for _, g := range rule.APIGroups {
		if g == "*" || g == gr.Group {
			groupOK = true
		}
	}
	for _, r := range rule.Resources {
		if r == "*" || r == gr.Resource {
			resOK = true
		}
	}
	for _, v := range rule.Verbs {
		if v == "*" || v == "get" || v == "list" || v == "watch" {
			readOK = true
		}
	}
	return groupOK && resOK && readOK && len(rule.ResourceNames) == 0
}

func coveredCredentialTypes(role *rbacv1.ClusterRole) []string {
	var covered []string
	for _, gr := range credentialExclusions() {
		for _, rule := range role.Rules {
			if ruleCovers(rule, gr) {
				covered = append(covered, gr.String())
				break
			}
		}
	}
	sort.Strings(covered)
	return covered
}

// The static manifest (also used by the script with --static-rules or when
// discovery fails) never grants read on a credential type, e.g. through
// resources "*" in management.cattle.io or fleet.cattle.io.
func TestStandaloneStaticRBACDoesNotCoverExcludedCredentialTypes(t *testing.T) {
	role := manifestClusterRole(t, readStandaloneManifest(t))
	assert.Empty(t, coveredCredentialTypes(role), "the ServiceAccount must not be able to read credential types")
}

// Discovery-generated rules: every excluded type the cluster serves is left
// out of the generated ClusterRole.
const fakeKubectlAllExcluded = `#!/bin/bash
state=$FAKE_STATE
echo "$*" >> "$state/calls"
case "$*" in
  version*) exit 0 ;;
  "auth can-i"*) echo yes ;;
  "get namespace "*) exit 1 ;;
  "get namespaces"*) printf 'default kube-system ' ;;
  "create namespace"*|"label "*|*" label "*) exit 0 ;;
  api-resources*) printf '%s\n' pods secrets configmaps events events.events.k8s.io \
      tokens.management.cattle.io clusterregistrationtokens.management.cattle.io samltokens.management.cattle.io \
      clusters.management.cattle.io settings.management.cattle.io \
      tokens.ext.cattle.io kubeconfigs.ext.cattle.io cloudcredentials.ext.cattle.io \
      contents.fleet.cattle.io bundles.fleet.cattle.io deployments.apps ;;
  *"create secret generic"*) exit 0 ;;
  *"apply -f"*)
    for a in "$@"; do [ -f "$a" ] && cp "$a" "$state/manifest.yaml"; done ;;
  *"get job"*|*"get pods"*) ;;
  *"get --raw /api/v1/namespaces/"*"/proxy/status?token="*)
    printf '{"Phase":"done","Error":false,"Progress":100,"FileName":"b.zip","FileSize":1}\n' ;;
  *port-forward*) exit 1 ;;
  *"/proxy/bundle?token="*) printf 'Z' ;;
  *delete*) exit 0 ;;
  *) echo "fake kubectl: unexpected $*" >&2; exit 1 ;;
esac
`

func TestCollectStandaloneGeneratedRBACExcludesCredentialTypes(t *testing.T) {
	state := t.TempDir()
	stubs := t.TempDir()
	writeFile(t, filepath.Join(stubs, "kubectl"), fakeKubectlAllExcluded, 0755)
	cmd := exec.Command("/bin/bash", filepath.Join(repoRoot(t), "hack", "collect-standalone.sh"), "--output", t.TempDir(), "--timeout", "60")
	cmd.Env = []string{"PATH=" + stubs + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "FAKE_STATE=" + state}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	b, err := os.ReadFile(filepath.Join(state, "manifest.yaml"))
	require.NoError(t, err)
	role := manifestClusterRole(t, string(b))
	assert.Empty(t, coveredCredentialTypes(role))
	// what is not a credential is still readable
	assert.True(t, ruleCoversAny(role, schema.GroupResource{Group: "management.cattle.io", Resource: "clusters"}))
	assert.True(t, ruleCoversAny(role, schema.GroupResource{Group: "fleet.cattle.io", Resource: "bundles"}))
	assert.True(t, ruleCoversAny(role, schema.GroupResource{Group: "apps", Resource: "deployments"}))
}

func ruleCoversAny(role *rbacv1.ClusterRole, gr schema.GroupResource) bool {
	for _, r := range role.Rules {
		if ruleCovers(r, gr) {
			return true
		}
	}
	return false
}

// The script's EXCLUDED (used to filter generated RBAC) is the manager's
// RancherCredentialResources, and the manifest excludes them with the flag.
func TestStandaloneExclusionListsMatchManager(t *testing.T) {
	var want []string
	for _, gr := range RancherCredentialResources {
		want = append(want, gr.String())
	}
	sort.Strings(want)

	script, err := os.ReadFile(filepath.Join(repoRoot(t), "hack", "collect-standalone.sh"))
	require.NoError(t, err)
	var scriptList []string
	for _, line := range strings.Split(string(script), "\n") {
		if strings.HasPrefix(line, "EXCLUDED=") {
			scriptList = strings.Fields(strings.Trim(strings.TrimPrefix(line, "EXCLUDED="), `"`))
		}
	}
	sort.Strings(scriptList)
	assert.Equal(t, want, scriptList, "hack/collect-standalone.sh EXCLUDED")

	job := manifestJob(t, readStandaloneManifest(t))
	assert.Contains(t, job.Spec.Template.Spec.Containers[0].Args, "--exclude-rancher-credentials")
	assert.Equal(t, "events.events.k8s.io", envValue(job.Spec.Template.Spec.Containers[0], "SUPPORT_BUNDLE_EXCLUDE_RESOURCES"))
}

// The standalone flow keeps the behaviour it had before the options became
// opt-in: every option it relies on is set in the manifest.
func TestStandaloneManifestEnablesOptions(t *testing.T) {
	args := manifestJob(t, readStandaloneManifest(t)).Spec.Template.Spec.Containers[0].Args
	for _, want := range []string{"--redact", "--secret-scan", "--exclude-rancher-credentials", "--node-collectors=auto",
		"--agent-hardened", "--node-targeting", "--strict-exit", "--skip-unready-node-pods", "--init-container-logs",
		"--pod-log-timeout=20m", "--pod-log-stream-timeout=2m", "--pod-log-limit-bytes=104857600",
		"--pod-log-tail-lines=500000", "--list-request-timeout=60s", "--list-resource-timeout=5m",
		"--node-bundle-max-bytes=2147483648", "--node-upload-budget-bytes=8589934592"} {
		assert.Contains(t, args, want)
	}
	assert.NotContains(t, args, "--self-cleanup", "the script deletes what it created itself")
}

// The core rule never grants secrets or the exec/proxy subresources, in the
// static manifest and in the one the script applies.
func TestStandaloneCoreRuleHasNoSecretsOrExec(t *testing.T) {
	state, out, _, err := runStandalone(t, "")
	require.NoError(t, err, out)
	applied, err := os.ReadFile(filepath.Join(state, "manifest.yaml"))
	require.NoError(t, err)
	for name, manifest := range map[string]string{"static": readStandaloneManifest(t), "applied": string(applied)} {
		role := manifestClusterRole(t, manifest)
		for _, gr := range []schema.GroupResource{{Resource: "secrets"}, {Resource: "pods/exec"}, {Resource: "pods/attach"},
			{Resource: "pods/portforward"}, {Resource: "nodes/proxy"}, {Resource: "services/proxy"}} {
			assert.False(t, ruleCoversAny(role, gr), "%s manifest grants %s", name, gr.String())
		}
	}
}

// standaloneDocs parses deploy/standalone/standalone.yaml.
func standaloneDocs(t *testing.T) (ns *corev1.Namespace, job *batchv1.Job) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "standalone", "standalone.yaml"))
	require.NoError(t, err)
	for _, doc := range strings.Split(string(b), "\n---\n") {
		var meta metav1.TypeMeta
		require.NoError(t, yaml.Unmarshal([]byte(doc), &meta))
		switch meta.Kind {
		case "Namespace":
			ns = &corev1.Namespace{}
			require.NoError(t, yaml.Unmarshal([]byte(doc), ns))
		case "Job":
			job = &batchv1.Job{}
			require.NoError(t, yaml.Unmarshal([]byte(doc), job))
		}
	}
	require.NotNil(t, ns)
	require.NotNil(t, job)
	return ns, job
}

func TestStandaloneManifestLetsTheManagerFindItsPod(t *testing.T) {
	ns, job := standaloneDocs(t)
	for _, mode := range []string{"enforce", "audit", "warn"} {
		assert.Equal(t, "privileged", ns.Labels["pod-security.kubernetes.io/"+mode])
	}

	tpl := job.Spec.Template
	assert.Equal(t, types.SupportBundleManager, tpl.Labels["app"])
	c := tpl.Spec.Containers[0]
	var bundleName string
	var podName *corev1.EnvVarSource
	for _, e := range c.Env {
		switch e.Name {
		case "SUPPORT_BUNDLE_NAME":
			bundleName = e.Value
		case ManagerPodNameEnv:
			podName = e.ValueFrom
		}
	}
	assert.Equal(t, bundleName, tpl.Labels[types.SupportBundleLabelKey])
	require.NotNil(t, podName)
	assert.Equal(t, "metadata.name", podName.FieldRef.FieldPath)

	// footprint: ephemeral storage requested and limited, consistent with the emptyDir
	req := c.Resources.Requests["ephemeral-storage"]
	lim := c.Resources.Limits["ephemeral-storage"]
	assert.False(t, req.IsZero())
	require.NotNil(t, tpl.Spec.Volumes[0].EmptyDir.SizeLimit)
	assert.GreaterOrEqual(t, lim.Cmp(*tpl.Spec.Volumes[0].EmptyDir.SizeLimit), 0)
}

func TestCollectStandaloneLabelsNamespaceForPodSecurity(t *testing.T) {
	state, out, _, _ := runStandalone(t, "")
	calls, err := os.ReadFile(filepath.Join(state, "calls"))
	require.NoError(t, err, out)
	assert.Contains(t, string(calls), "pod-security.kubernetes.io/enforce=privileged")
	assert.Contains(t, string(calls), "pod-security.kubernetes.io/warn=privileged")
}
