package manager

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func agentEnv(ds *appsv1.DaemonSet) map[string]string {
	env := map[string]string{}
	for _, e := range ds.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	return env
}

// upstreamAgentDaemonSet is the agent DaemonSet as the manager built it
// before the opt-in options existed.
func upstreamAgentDaemonSet(bundle, ns, image, managerURL, collector, pullPolicy string, owner *corev1.Pod) *appsv1.DaemonSet {
	labels := map[string]string{"app": "support-bundle-agent", "rancher/supportbundle": bundle}
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "supportbundle-agent-" + bundle,
			Namespace: ns,
			OwnerReferences: []metav1.OwnerReference{
				{Name: owner.Name, Kind: "Pod", UID: owner.UID, APIVersion: "v1"},
			},
		},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					NodeSelector: map[string]string{},
					Tolerations:  []corev1.Toleration{},
					Containers: []corev1.Container{{
						Name:            "agent",
						Image:           image,
						Args:            []string{"/usr/bin/support-bundle-collector.sh"},
						ImagePullPolicy: corev1.PullPolicy(pullPolicy),
						SecurityContext: &corev1.SecurityContext{
							Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYSLOG"}},
						},
						Env: []corev1.EnvVar{
							{Name: "SUPPORT_BUNDLE_HOST_PATH", Value: "/host"},
							{Name: "SUPPORT_BUNDLE_NODE_NAME", ValueFrom: &corev1.EnvVarSource{
								FieldRef: &corev1.ObjectFieldSelector{FieldPath: "spec.nodeName"},
							}},
							{Name: "SUPPORT_BUNDLE_MANAGER_URL", Value: managerURL},
							{Name: "SUPPORT_BUNDLE_COLLECTOR", Value: collector},
						},
						VolumeMounts: []corev1.VolumeMount{{Name: "host", MountPath: "/host"}},
					}},
					Volumes: []corev1.Volume{{
						Name:         "host",
						VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}},
					}},
				},
			},
		},
	}
}

// With no option set, the agent DaemonSet is exactly the historical one.
func TestBuildDaemonSetDefaultIsUnchanged(t *testing.T) {
	owner := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "manager-pod-123", UID: types.UID("uid-1234")}}
	sbm := &SupportBundleManager{BundleName: "b1", PodNamespace: "harvester-system", ImagePullPolicy: "IfNotPresent"}
	got := (&AgentDaemonSet{sbm: sbm}).buildDaemonSet("img:1", "http://10.0.0.1:8080", owner)
	want := upstreamAgentDaemonSet("b1", "harvester-system", "img:1", "http://10.0.0.1:8080", "", "IfNotPresent", owner)
	assert.Equal(t, want, got)

	// the Harvester controller's options do not change it either
	sbm = &SupportBundleManager{BundleName: "b1", PodNamespace: "harvester-system", ImagePullPolicy: "IfNotPresent",
		BundleCollectors: []string{"harvester"}, NodeSelector: "a=b", TaintToleration: "k=v:NoSchedule"}
	got = (&AgentDaemonSet{sbm: sbm}).buildDaemonSet("img:1", "http://10.0.0.1:8080", owner)
	want = upstreamAgentDaemonSet("b1", "harvester-system", "img:1", "http://10.0.0.1:8080", "", "IfNotPresent", owner)
	want.Spec.Template.Spec.NodeSelector = map[string]string{"a": "b"}
	want.Spec.Template.Spec.Tolerations = []corev1.Toleration{{Key: "k", Value: "v", Operator: corev1.TolerationOpEqual, Effect: corev1.TaintEffectNoSchedule}}
	assert.Equal(t, want, got)
}

// Longhorn's own run (SUPPORT_BUNDLE_COLLECTOR=longhorn) gets hostPID and
// LONGHORN_LOG_PATH, as it always did.
func TestBuildDaemonSetLonghorn(t *testing.T) {
	t.Setenv("LONGHORN_LOG_PATH", "/var/log/longhorn")
	owner := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "m", UID: "u"}}
	sbm := &SupportBundleManager{BundleName: "lh", PodNamespace: "longhorn-system", SpecifyCollector: "longhorn",
		ImagePullPolicy: "IfNotPresent", RegistrySecret: "my-registry-secret"}
	got := (&AgentDaemonSet{sbm: sbm}).buildDaemonSet("img", "http://m", owner)

	want := upstreamAgentDaemonSet("lh", "longhorn-system", "img", "http://m", "longhorn", "IfNotPresent", owner)
	want.Spec.Template.Spec.HostPID = true
	c := &want.Spec.Template.Spec.Containers[0]
	c.Env = append(c.Env, corev1.EnvVar{Name: "LONGHORN_LOG_PATH", Value: "/var/log/longhorn"})
	want.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "my-registry-secret"}}
	assert.Equal(t, want, got)
}

// Each optional agent variable is set by its option only.
func TestBuildDaemonSetOptionalEnv(t *testing.T) {
	cases := map[string]struct {
		sbm  *SupportBundleManager
		want map[string]string
	}{
		"none":              {&SupportBundleManager{}, map[string]string{}},
		"redact":            {&SupportBundleManager{Redact: true}, map[string]string{RedactEnv: "true"}},
		"supportconfig":     {&SupportBundleManager{NodeSupportconfig: true}, map[string]string{NodeSupportconfigEnv: "true"}},
		"token":             {&SupportBundleManager{AccessToken: "tok"}, map[string]string{AccessTokenEnv: "tok"}},
		"mode":              {&SupportBundleManager{CollectorMode: "harvester"}, map[string]string{CollectorModeEnv: "harvester"}},
		"auto (light mode)": {&SupportBundleManager{NodeCollectors: "auto"}, map[string]string{NodeCollectorsEnv: "auto", CollectorModeEnv: "light", "LONGHORN_LOG_PATH": ""}},
		"auto harvester":    {&SupportBundleManager{NodeCollectors: "auto", CollectorMode: "Harvester"}, map[string]string{NodeCollectorsEnv: "auto", CollectorModeEnv: "harvester", "LONGHORN_LOG_PATH": ""}},
	}
	base := map[string]bool{"SUPPORT_BUNDLE_HOST_PATH": true, "SUPPORT_BUNDLE_NODE_NAME": true, "SUPPORT_BUNDLE_MANAGER_URL": true, "SUPPORT_BUNDLE_COLLECTOR": true}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LONGHORN_LOG_PATH", "")
			env := agentEnv((&AgentDaemonSet{sbm: tc.sbm}).buildDaemonSet("img", "http://m", nil))
			for k := range base {
				delete(env, k)
			}
			assert.Equal(t, tc.want, env)
		})
	}
	// the automatic collectors read the host's namespaces (collector-rke2)
	ds := (&AgentDaemonSet{sbm: &SupportBundleManager{NodeCollectors: "auto"}}).buildDaemonSet("img", "http://m", nil)
	assert.True(t, ds.Spec.Template.Spec.HostPID)
}

func TestBuildDaemonSetHardened(t *testing.T) {
	sbm := &SupportBundleManager{BundleName: "test-bundle", AgentHardened: true}
	ds := (&AgentDaemonSet{sbm: sbm}).buildDaemonSet("img", "http://m", nil)
	spec := ds.Spec.Template.Spec
	container := spec.Containers[0]

	assert.True(t, spec.HostPID, "HostPID for diagnostic access")
	require.NotNil(t, spec.AutomountServiceAccountToken, "agents only talk to the manager")
	assert.False(t, *spec.AutomountServiceAccountToken)
	assert.True(t, container.VolumeMounts[0].ReadOnly, "host is mounted read-only")
	require.NotNil(t, container.VolumeMounts[0].RecursiveReadOnly)
	assert.Equal(t, corev1.RecursiveReadOnlyIfPossible, *container.VolumeMounts[0].RecursiveReadOnly)
	assert.Equal(t, "spc_t", container.SecurityContext.SELinuxOptions.Type)
	// no CPU request: a node fully allocated by VMs must still run the agent
	assert.True(t, container.Resources.Requests.Cpu().IsZero())
	assert.Equal(t, "64Mi", container.Resources.Requests.Memory().String(), "explicit, or Kubernetes defaults it to the 512Mi limit")
	assert.False(t, container.Resources.Requests.StorageEphemeral().IsZero())
	assert.False(t, container.Resources.Limits.Memory().IsZero())
	require.Len(t, container.VolumeMounts, 2)
	assert.Equal(t, agentCachePath, container.VolumeMounts[1].MountPath)
	require.Len(t, spec.Volumes, 2)
	require.NotNil(t, spec.Volumes[0].EmptyDir)
	assert.Equal(t, "2Gi", spec.Volumes[0].EmptyDir.SizeLimit.String())
	assert.Equal(t, "/", spec.Volumes[1].HostPath.Path)
	assert.Equal(t, map[string]string{}, spec.NodeSelector, "the node selector is not changed by --agent-hardened")
}

func TestBuildDaemonSetHardenedHostMountWritableOnlyWhenNeeded(t *testing.T) {
	cases := map[string]struct {
		sbm      *SupportBundleManager
		writable bool
	}{
		"default":                      {&SupportBundleManager{}, false},
		"node supportconfig requested": {&SupportBundleManager{NodeSupportconfig: true}, true},
		"harvester mode":               {&SupportBundleManager{CollectorMode: "harvester"}, true},
		"light mode":                   {&SupportBundleManager{CollectorMode: "light"}, false},
		"harvester module, no mode":    {&SupportBundleManager{BundleCollectors: []string{"cluster", "default", "harvester"}}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tc.sbm.AgentHardened = true
			ds := (&AgentDaemonSet{sbm: tc.sbm}).buildDaemonSet("img", "http://m", nil)
			mount := ds.Spec.Template.Spec.Containers[0].VolumeMounts[0]
			assert.Equal(t, !tc.writable, mount.ReadOnly)
			limit := ds.Spec.Template.Spec.Containers[0].Resources.Limits.Memory().Value()
			if tc.writable {
				assert.Nil(t, mount.RecursiveReadOnly)
				assert.GreaterOrEqual(t, limit, int64(2<<30), "supportconfig needs headroom")
			} else {
				assert.Equal(t, int64(512<<20), limit)
			}
		})
	}
}

func TestValidateOptions(t *testing.T) {
	assert.NoError(t, (&SupportBundleManager{}).validateOptions())
	assert.NoError(t, (&SupportBundleManager{CollectorMode: "light", NodeCollectors: "auto"}).validateOptions())
	assert.Error(t, (&SupportBundleManager{CollectorMode: "full"}).validateOptions())
	assert.Error(t, (&SupportBundleManager{NodeCollectors: "all"}).validateOptions())
}

func TestBuildDaemonSetNodeTargeting(t *testing.T) {
	sbm := &SupportBundleManager{NodeSelector: "pool=storage"}
	ds := (&AgentDaemonSet{sbm: sbm}).buildDaemonSet("img", "http://m", nil)
	assert.Equal(t, map[string]string{"pool": "storage"}, ds.Spec.Template.Spec.NodeSelector, "unchanged without --node-targeting")
	assert.Nil(t, ds.Spec.Template.Spec.Affinity)

	sbm.NodeTargeting = true
	agents := &AgentDaemonSet{sbm: sbm, targets: []string{"n1", "n2"}}
	ds = agents.buildDaemonSet("img", "http://m", nil)
	assert.Equal(t, map[string]string{"pool": "storage", "kubernetes.io/os": "linux"}, ds.Spec.Template.Spec.NodeSelector)
	require.NotNil(t, ds.Spec.Template.Spec.Affinity)
	assert.Len(t, ds.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms, 2)

	sbm = &SupportBundleManager{NodeSelector: "kubernetes.io/os=windows", NodeTargeting: true}
	ds = (&AgentDaemonSet{sbm: sbm}).buildDaemonSet("img", "http://m", nil)
	assert.Equal(t, "windows", ds.Spec.Template.Spec.NodeSelector["kubernetes.io/os"], "an explicit OS choice is respected")
}

// The hardened agent works in a bounded emptyDir, with small requests.
func TestBuildDaemonSetHardenedBoundsDisk(t *testing.T) {
	m := &SupportBundleManager{BundleName: "b", PodNamespace: "ns", AgentHardened: true}
	spec := (&AgentDaemonSet{sbm: m}).buildDaemonSet("img", "http://x", nil).Spec.Template.Spec
	c := spec.Containers[0]
	var cache *corev1.Volume
	for i := range spec.Volumes {
		if spec.Volumes[i].Name == "cache" {
			cache = &spec.Volumes[i]
		}
	}
	require.NotNil(t, cache, "the agent works in a bounded emptyDir, not the container layer")
	require.NotNil(t, cache.EmptyDir.SizeLimit)
	assert.Equal(t, "2Gi", cache.EmptyDir.SizeLimit.String())
	mounted := false
	for _, vm := range c.VolumeMounts {
		if vm.Name == "cache" && vm.MountPath == "/tmp/support-bundle" {
			mounted = true
		}
	}
	assert.True(t, mounted, "mounted at the collector script's default OUTPUT_DIR")
	assert.Equal(t, "2560Mi", c.Resources.Limits.StorageEphemeral().String())
	assert.Equal(t, resource.MustParse("64Mi"), c.Resources.Requests[corev1.ResourceEphemeralStorage])
	assert.True(t, c.Resources.Requests.Cpu().IsZero())
	assert.Equal(t, "64Mi", c.Resources.Requests.Memory().String())
}

// supportconfig gets a larger working directory.
func TestBuildDaemonSetSupportconfigCacheIsLarger(t *testing.T) {
	m := &SupportBundleManager{BundleName: "b", PodNamespace: "ns", AgentHardened: true, NodeSupportconfig: true}
	spec := (&AgentDaemonSet{sbm: m}).buildDaemonSet("img", "http://x", nil).Spec.Template.Spec
	found := false
	for _, v := range spec.Volumes {
		if v.Name == "cache" {
			found = true
			assert.Equal(t, "4Gi", v.EmptyDir.SizeLimit.String())
		}
	}
	assert.True(t, found)
}
