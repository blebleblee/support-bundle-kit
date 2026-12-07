package manager

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func agentTokenEnv(t *testing.T, sbm *SupportBundleManager, managerPod *corev1.Pod) corev1.EnvVar {
	t.Helper()
	ds := (&AgentDaemonSet{sbm: sbm}).buildDaemonSet("img", "http://m", managerPod)
	for _, e := range ds.Spec.Template.Spec.Containers[0].Env {
		if e.Name == AccessTokenEnv {
			return e
		}
	}
	t.Fatal("no access token in the agent env")
	return corev1.EnvVar{}
}

// The token is not copied into the DaemonSet spec when the manager reads
// it from a Secret.
func TestBuildDaemonSetTokenFromManagerSecret(t *testing.T) {
	sbm := &SupportBundleManager{BundleName: "run-1", AccessToken: "s3cr3t-run-token"}
	ref := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "sb-token"}, Key: "token"}
	managerPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "m", UID: "u"}, Spec: corev1.PodSpec{Containers: []corev1.Container{
		{Name: "sidecar"},
		{Name: "manager", Env: []corev1.EnvVar{{Name: AccessTokenEnv, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: ref}}}},
	}}}

	e := agentTokenEnv(t, sbm, managerPod)
	assert.Empty(t, e.Value)
	require.NotNil(t, e.ValueFrom)
	require.NotNil(t, e.ValueFrom.SecretKeyRef)
	assert.Equal(t, "sb-token", e.ValueFrom.SecretKeyRef.Name)
	assert.Equal(t, "token", e.ValueFrom.SecretKeyRef.Key)
	assert.NotSame(t, ref, e.ValueFrom.SecretKeyRef, "the manager pod's spec is not shared")

	// --access-token on the manager's command line overrides the env: the
	// Secret may hold another value, so the literal is used
	sbm.AccessTokenFromFlag = true
	e = agentTokenEnv(t, sbm, managerPod)
	assert.Equal(t, "s3cr3t-run-token", e.Value)
	assert.Nil(t, e.ValueFrom)
	sbm.AccessTokenFromFlag = false

	// two containers naming different Secrets: the manager's own cannot be
	// told apart, so the literal is used
	other := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "other"}, Key: "token"}
	managerPod.Spec.Containers[0].Env = []corev1.EnvVar{{Name: AccessTokenEnv, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: other}}}
	assert.Equal(t, "s3cr3t-run-token", agentTokenEnv(t, sbm, managerPod).Value)
	// the same Secret in both: it is used
	managerPod.Spec.Containers[0].Env[0].ValueFrom.SecretKeyRef = ref.DeepCopy()
	assert.Equal(t, "sb-token", agentTokenEnv(t, sbm, managerPod).ValueFrom.SecretKeyRef.Name)
	managerPod.Spec.Containers[0].Env = nil

	// literal env or no manager pod: the literal is the only way
	managerPod.Spec.Containers[1] = corev1.Container{Name: "manager", Env: []corev1.EnvVar{{Name: AccessTokenEnv, Value: "s3cr3t-run-token"}}}
	assert.Equal(t, "s3cr3t-run-token", agentTokenEnv(t, sbm, managerPod).Value)
	assert.Equal(t, "s3cr3t-run-token", agentTokenEnv(t, sbm, nil).Value)
}
