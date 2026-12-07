package objects

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
)

func writeYAML(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
}

func TestMissingYamlDirsAreNotErrors(t *testing.T) {
	bundle := t.TempDir()

	crds, clusterObjs, err := GenerateClusterScopedRuntimeObjects(bundle)
	assert.NoError(t, err)
	assert.Empty(t, crds)
	assert.Empty(t, clusterObjs)

	nonpods, pods, err := GenerateNamespacedRuntimeObjects(bundle)
	assert.NoError(t, err)
	assert.Empty(t, nonpods)
	assert.Empty(t, pods)
}

const podListYAML = `apiVersion: v1
kind: List
items:
- apiVersion: v1
  kind: Pod
  metadata:
    name: p
    namespace: ns
  spec:
    containers:
    - name: c
      image: i
`

const configMapListYAML = `apiVersion: v1
kind: List
items:
- apiVersion: v1
  kind: ConfigMap
  metadata:
    name: cm
    namespace: ns
`

const eventListYAML = `apiVersion: v1
kind: List
items:
- apiVersion: v1
  kind: Event
  metadata:
    name: e
    namespace: ns
`

func TestNamespacedClassificationIgnoresAbsolutePath(t *testing.T) {
	// The bundle lives below directories named like the markers the old code
	// searched for in the absolute path.
	bundle := filepath.Join(t.TempDir(), "events", "pods.yaml-dir", "bundle")
	ns := filepath.Join(bundle, "yamls", "namespaced", "ns")
	writeYAML(t, filepath.Join(ns, "v1", "pods.yaml"), podListYAML)
	writeYAML(t, filepath.Join(ns, "v1", "configmaps.yaml"), configMapListYAML)
	writeYAML(t, filepath.Join(ns, "v1", "events.yaml"), eventListYAML)
	writeYAML(t, filepath.Join(ns, "metrics.k8s.io", "v1beta1", "pods.yaml"), configMapListYAML)

	nonpods, pods, err := GenerateNamespacedRuntimeObjects(bundle)
	require.NoError(t, err)

	kinds := func(objs []runtime.Object) map[string]int {
		k := map[string]int{}
		for _, o := range objs {
			k[o.GetObjectKind().GroupVersionKind().Kind]++
		}
		return k
	}
	// pods and events go to the second pass, everything else first
	assert.Equal(t, map[string]int{"Pod": 1, "Event": 1}, kinds(pods))
	assert.Equal(t, map[string]int{"ConfigMap": 2}, kinds(nonpods), "metrics pods.yaml is not treated as pods")
}

func TestClusterClassificationUsesGroupDirectory(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "apiextensions.k8s.io-backup", "bundle")
	cluster := filepath.Join(bundle, "yamls", "cluster")
	writeYAML(t, filepath.Join(cluster, "v1", "namespaces.yaml"), `apiVersion: v1
kind: List
items:
- apiVersion: v1
  kind: Namespace
  metadata:
    name: ns
`)
	writeYAML(t, filepath.Join(cluster, "apiextensions.k8s.io", "v1", "customresourcedefinitions.yaml"), `apiVersion: v1
kind: List
items:
- apiVersion: apiextensions.k8s.io/v1
  kind: CustomResourceDefinition
  metadata:
    name: things.example.io
`)
	crds, clusterObjs, err := GenerateClusterScopedRuntimeObjects(bundle)
	require.NoError(t, err)
	assert.Len(t, crds, 1)
	assert.Len(t, clusterObjs, 1)
	assert.Equal(t, []string{"things.example.io"}, crdNames(crds))
}

func TestCoreEventGetsReportingComponent(t *testing.T) {
	core := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Event",
		"metadata": map[string]interface{}{"name": "e", "creationTimestamp": "2024-01-01T00:00:00Z"},
	}}
	require.NoError(t, cleanupEvent(core))
	rc, _, _ := unstructured.NestedString(core.Object, "reportingComponent")
	ri, _, _ := unstructured.NestedString(core.Object, "reportingInstance")
	assert.Equal(t, "sim-generated", rc)
	assert.Equal(t, "sim-generated", ri)
	_, found, _ := unstructured.NestedString(core.Object, "reportingController")
	assert.False(t, found, "reportingController is not a core v1 Event field")

	ev := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "events.k8s.io/v1", "kind": "Event",
		"metadata": map[string]interface{}{"name": "e"},
	}}
	require.NoError(t, cleanupEvent(ev))
	ctrl, _, _ := unstructured.NestedString(ev.Object, "reportingController")
	assert.Equal(t, "sim-generated", ctrl)

	kept := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Event", "reportingComponent": "kubelet",
		"metadata": map[string]interface{}{"name": "e"},
	}}
	require.NoError(t, cleanupEvent(kept))
	rc, _, _ = unstructured.NestedString(kept.Object, "reportingComponent")
	assert.Equal(t, "kubelet", rc)
}

func TestApplyObjectsRecordsUnmappableKinds(t *testing.T) {
	// No apiserver: every GVR lookup fails. The load must continue and record
	// failed objects instead of returning an error.
	o, err := NewObjectManager(context.Background(), &rest.Config{Host: "http://127.0.0.1:1"}, t.TempDir())
	require.NoError(t, err)

	objs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "flowcontrol.apiserver.k8s.io/v1beta2", "kind": "FlowSchema",
			"metadata": map[string]interface{}{"name": "a"},
		}},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "example.io/v1", "kind": "Thing",
			"metadata": map[string]interface{}{"name": "b", "namespace": "ns"},
		}},
	}
	err = o.ApplyObjects(objs, false, nil, nil)
	assert.NoError(t, err)
	assert.Len(t, o.failedObjs, 2)
}

func TestIsEstablished(t *testing.T) {
	established := &unstructured.Unstructured{Object: map[string]interface{}{
		"status": map[string]interface{}{"conditions": []interface{}{
			map[string]interface{}{"type": "NamesAccepted", "status": "True"},
			map[string]interface{}{"type": "Established", "status": "True"},
		}},
	}}
	assert.True(t, isEstablished(established))

	notYet := &unstructured.Unstructured{Object: map[string]interface{}{
		"status": map[string]interface{}{"conditions": []interface{}{
			map[string]interface{}{"type": "Established", "status": "False"},
		}},
	}}
	assert.False(t, isEstablished(notYet))
	assert.False(t, isEstablished(&unstructured.Unstructured{Object: map[string]interface{}{}}))
}

func TestCrdNamesSkipsOtherKinds(t *testing.T) {
	objs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
			"metadata": map[string]interface{}{"name": "a.example.io"},
		}},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]interface{}{"name": "x"},
		}},
	}
	assert.Equal(t, []string{"a.example.io"}, crdNames(objs))
	_ = metav1.Now()
}

func TestCoreEventKeepsLegacyFields(t *testing.T) {
	ev := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Event",
		"metadata":       map[string]interface{}{"name": "e", "namespace": "ns", "creationTimestamp": "2024-01-01T00:00:00Z"},
		"count":          int64(42),
		"firstTimestamp": "2024-01-01T00:00:00Z",
		"lastTimestamp":  "2024-01-02T00:00:00Z",
		"source":         map[string]interface{}{"component": "kubelet", "host": "node1"},
		"eventTime":      nil, // a real null, as serialised by the apiserver
		"reason":         "BackOff",
	}}
	require.NoError(t, cleanupEvent(ev))
	assert.Equal(t, int64(42), ev.Object["count"])
	assert.Equal(t, "2024-01-01T00:00:00Z", ev.Object["firstTimestamp"])
	assert.Equal(t, "2024-01-02T00:00:00Z", ev.Object["lastTimestamp"])
	assert.Equal(t, "kubelet", ev.Object["source"].(map[string]interface{})["component"])
	assert.NotContains(t, ev.Object, "eventTime", "no eventTime is fabricated when timestamps exist")
	assert.NotContains(t, ev.Object, "reportingComponent", "reporting defaults are only needed with eventTime")
}

func TestCoreEventWithoutTimestampsGetsEventTime(t *testing.T) {
	ev := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Event",
		"metadata":  map[string]interface{}{"name": "e", "creationTimestamp": "2024-01-01T00:00:00Z"},
		"eventTime": nil,
	}}
	require.NoError(t, cleanupEvent(ev))
	assert.Equal(t, "2024-01-01T00:00:00.000000Z", ev.Object["eventTime"])
	for _, f := range []string{"reportingComponent", "reportingInstance", "action", "reason"} {
		assert.Equal(t, "sim-generated", ev.Object[f], f)
	}
}

func TestCoreEventWithEventTimeKeepsIt(t *testing.T) {
	ev := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Event",
		"metadata":           map[string]interface{}{"name": "e"},
		"eventTime":          "2024-01-01T00:00:00.123456Z",
		"reportingComponent": "kubelet",
		"reportingInstance":  nil,
		"series":             map[string]interface{}{"count": int64(1)},
	}}
	require.NoError(t, cleanupEvent(ev))
	assert.Equal(t, "2024-01-01T00:00:00.123456Z", ev.Object["eventTime"])
	assert.Equal(t, "kubelet", ev.Object["reportingComponent"])
	assert.Equal(t, "sim-generated", ev.Object["reportingInstance"])
	assert.NotContains(t, ev.Object, "series")
}

func TestApplyObjectsRecordsCleanupFailures(t *testing.T) {
	o, err := NewObjectManager(context.Background(), &rest.Config{Host: "http://127.0.0.1:1"}, t.TempDir())
	require.NoError(t, err)
	// housekeeping fails on a LoadBalancer whose listeners are not a list;
	// the load must record it and continue with the next object
	objs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "loadbalancer.harvesterhci.io/v1beta1", "kind": "LoadBalancer",
			"metadata": map[string]interface{}{"name": "lb", "namespace": "ns"},
			"spec":     map[string]interface{}{"listeners": "not-a-list"},
		}},
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "example.io/v1", "kind": "Thing",
			"metadata": map[string]interface{}{"name": "b", "namespace": "ns"},
		}},
	}
	err = o.ApplyObjects(objs, false, nil, nil)
	assert.NoError(t, err)
	require.Len(t, o.failedObjs, 2, "the next object is still processed")
	assert.Contains(t, fmt.Sprint(o.failedObjs[0]), "cleanup")
}

func TestDedupeEventFilesPrefersCoreEvents(t *testing.T) {
	dir := "/b/yamls/namespaced"
	files := []string{
		dir + "/a/events.k8s.io/v1/events.yaml",
		dir + "/a/v1/events.yaml",
		dir + "/b/events.k8s.io/v1/events.yaml",
	}
	assert.Equal(t, []string{
		dir + "/a/v1/events.yaml",
		dir + "/b/events.k8s.io/v1/events.yaml",
	}, dedupeEventFiles(dir, files))
}

func TestNodesPointAtTheSimulatedKubelet(t *testing.T) {
	node := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Node", "metadata": map[string]interface{}{"name": "n1"},
		"status": map[string]interface{}{"daemonEndpoints": map[string]interface{}{"kubeletEndpoint": map[string]interface{}{"Port": int64(10250)}}},
	}}
	require.NoError(t, nodeKubeletPort(node, 41250))
	port, _, _ := unstructured.NestedInt64(node.Object, "status", "daemonEndpoints", "kubeletEndpoint", "Port")
	assert.Equal(t, int64(41250), port)

	noStatus := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "Node", "metadata": map[string]interface{}{"name": "n2"}}}
	require.NoError(t, nodeKubeletPort(noStatus, 41250))
	_, found, _ := unstructured.NestedMap(noStatus.Object, "status")
	assert.False(t, found)
}
