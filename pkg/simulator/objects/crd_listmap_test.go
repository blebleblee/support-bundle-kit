package objects

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/install"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/rancher/support-bundle-kit/pkg/simulator/apiserver"
	"github.com/rancher/support-bundle-kit/pkg/simulator/certs"
	"github.com/rancher/support-bundle-kit/pkg/simulator/etcd"
	"github.com/rancher/support-bundle-kit/pkg/simulator/ports"
)

// cert-manager CRDs (challenges.acme.cert-manager.io, issuers,
// clusterissuers) carry pod template fields copied from core types, e.g.
// imagePullSecrets:
//
//	type: array
//	x-kubernetes-list-type: map
//	x-kubernetes-list-map-keys: [name]
//	items:
//	  properties:
//	    name: {type: string, default: ""}
//
// The apiserver requires a list-map key to be required or defaulted. The
// collector writes `default: ""` as `default: "null"` (collectors/sanitize.go
// normalizeValue), and the simulator deletes every "null" string on load
// (objects/apply.go cleanupObjects), so the CRD reaches the simulator's
// apiserver without the default and is rejected with "this property is in
// x-kubernetes-list-map-keys, so it must have a default or be a required
// property". Its custom resources then fail as "kind is not served". The
// simulator must keep such a default.

// listMapCRD returns a cluster-scoped CRD in bundle List format whose
// spec.pullSecrets is a list-map keyed by name; defaultLine and requiredLine
// are extra YAML lines for the key property and the items schema.
func listMapCRD(defaultLine, requiredLine string) string {
	return `apiVersion: v1
kind: List
items:
- apiVersion: apiextensions.k8s.io/v1
  kind: CustomResourceDefinition
  metadata:
    name: issuers.example.k2.io
  spec:
    group: example.k2.io
    names:
      kind: Issuer
      listKind: IssuerList
      plural: issuers
      singular: issuer
    scope: Cluster
    versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                pullSecrets:
                  type: array
                  x-kubernetes-list-type: map
                  x-kubernetes-list-map-keys:
                  - name
                  items:
                    type: object
` + requiredLine + `                    properties:
                      name:
                        type: string
` + defaultLine
}

const issuerCR = `apiVersion: v1
kind: List
items:
- apiVersion: example.k2.io/v1
  kind: Issuer
  metadata:
    name: letsencrypt
  spec:
    pullSecrets:
    - name: regcred
`

// loadCRDLikeSimulator reads a bundle CRD file and runs the same cleanup the
// simulator runs before submitting it, then converts it for validation.
func loadCRDLikeSimulator(t *testing.T, content string) *apiextensions.CustomResourceDefinition {
	t.Helper()
	path := filepath.Join(t.TempDir(), "customresourcedefinitions.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	objs, err := GenerateUnstructuredObjects(path)
	require.NoError(t, err)
	require.Len(t, objs, 1)
	u := objs[0]
	require.NoError(t, cleanupObjects(u.Object))
	require.NoError(t, objectHousekeeping(u))

	v1crd := &apiextv1.CustomResourceDefinition{}
	require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, v1crd))
	scheme := runtime.NewScheme()
	install.Install(scheme)
	internal := &apiextensions.CustomResourceDefinition{}
	require.NoError(t, scheme.Convert(v1crd, internal, nil))
	// as the apiserver sets it on create
	internal.Status.StoredVersions = []string{"v1"}
	return internal
}

func validateCRD(t *testing.T, content string) string {
	t.Helper()
	errs := validation.ValidateCustomResourceDefinition(context.Background(), loadCRDLikeSimulator(t, content))
	return errs.ToAggregate().Error()
}

func validateCRDErrs(t *testing.T, content string) []string {
	t.Helper()
	var out []string
	for _, e := range validation.ValidateCustomResourceDefinition(context.Background(), loadCRDLikeSimulator(t, content)) {
		out = append(out, e.Error())
	}
	return out
}

// The schema shape itself: a list-map key without default that is not
// required is invalid for any apiserver (this is the error seen in the
// simulator log for the cert-manager CRDs). The simulator's CRD
// housekeeping gives such a key the zero value of its type as default, so
// bundles written before the collector kept `default: ""` load as well.
func TestListMapKeyWithoutDefaultOrRequiredIsRejected(t *testing.T) {
	crd := loadCRDLikeSimulator(t, listMapCRD("", ""))
	assert.Empty(t, validation.ValidateCustomResourceDefinition(context.Background(), crd))
	validationSchema := crd.Spec.Validation
	if validationSchema == nil {
		validationSchema = crd.Spec.Versions[0].Schema
	}
	def := validationSchema.OpenAPIV3Schema.Properties["spec"].Properties["pullSecrets"].Items.Schema.Properties["name"].Default
	require.NotNil(t, def)
	assert.Equal(t, "", *def)

	// without the housekeeping the apiserver rejects it
	path := filepath.Join(t.TempDir(), "crd.yaml")
	require.NoError(t, os.WriteFile(path, []byte(listMapCRD("", "")), 0644))
	objs, err := GenerateUnstructuredObjects(path)
	require.NoError(t, err)
	v1crd := &apiextv1.CustomResourceDefinition{}
	require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(objs[0].Object, v1crd))
	scheme := runtime.NewScheme()
	install.Install(scheme)
	internal := &apiextensions.CustomResourceDefinition{}
	require.NoError(t, scheme.Convert(v1crd, internal, nil))
	internal.Status.StoredVersions = []string{"v1"}
	errs := validation.ValidateCustomResourceDefinition(context.Background(), internal)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), "x-kubernetes-list-map-keys, so it must have a default or be a required property")
}

// A CRD the apiserver still rejects is loaded with a permissive schema.
func TestRelaxCRDSchemas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crd.yaml")
	require.NoError(t, os.WriteFile(path, []byte(listMapCRD("", "")), 0644))
	objs, err := GenerateUnstructuredObjects(path)
	require.NoError(t, err)
	u := objs[0]
	require.True(t, relaxCRDSchemas(u))
	assert.Equal(t, "true", u.GetAnnotations()[SchemaRelaxedAnnotation])
	versions, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
	schemaObj := versions[0].(map[string]interface{})["schema"].(map[string]interface{})["openAPIV3Schema"].(map[string]interface{})
	assert.Equal(t, true, schemaObj["x-kubernetes-preserve-unknown-fields"])
	assert.Nil(t, schemaObj["properties"])
}

// Controls: a required key, or a non-empty default, survive the simulator's
// cleanup and validate.
func TestListMapKeyRequiredOrDefaultedLoads(t *testing.T) {
	assert.Empty(t, validateCRDErrs(t, listMapCRD("", "                    required: [name]\n")))
	assert.Empty(t, validateCRDErrs(t, listMapCRD("                        default: x\n", "")))
}

// What the bundle actually contains for cert-manager: the cluster's
// `default: ""` written as "null" by the collector. The simulator must load
// it as a valid CRD (with default "").
func TestListMapKeyWithEmptyStringDefaultLoads(t *testing.T) {
	errs := validateCRDErrs(t, listMapCRD(`                        default: "null"`+"\n", ""))
	assert.Empty(t, errs, "a CRD that was valid in the source cluster must load in the simulator")
}

// Same CRD, unquoted null as a hand-edited bundle might have it: dropping a
// real null default is correct and the apiserver rejects it; documents the
// difference between "null" (placeholder for "") and null.
func TestListMapKeyWithRealNullDefaultIsRejected(t *testing.T) {
	msg := validateCRD(t, listMapCRD("                        default: null\n", ""))
	assert.Contains(t, msg, "must have a default or be a required property")
}

// startSimAPIServer runs the embedded etcd and apiserver on free ports.
func startSimAPIServer(t *testing.T) *apiserver.APIServerConfig {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	a := apiserver.NewAPIServerConfig(apiserver.DefaultClientQPS, apiserver.DefaultClientBurst)
	generatedCerts, err := certs.GenerateCerts([]string{"localhost", "127.0.0.1"}, dir)
	require.NoError(t, err)
	a.Certs = generatedCerts
	p, err := ports.Resolve(ports.Ports{}, dir)
	require.NoError(t, err)
	a.Port, a.KubeletPort = p.APIServer, p.Kubelet
	etcdConfig, err := etcd.RunEmbeddedEtcdOnPorts(ctx, dir, a.Certs, p.Etcd, p.EtcdPeer)
	require.NoError(t, err)
	a.Etcd = etcdConfig
	require.NoError(t, a.GenerateKubeConfig(filepath.Join(dir, "admin.kubeconfig")))

	eg, egctx := errgroup.WithContext(ctx)
	eg.Go(func() error { return a.RunAPIServer(egctx, apiserver.DefaultServiceClusterIP) })

	om, err := NewObjectManager(ctx, a.Config, dir)
	require.NoError(t, err)
	require.NoError(t, om.WaitForNamespaces(90*time.Second))
	return &a
}

// End to end through the simulator: CRD and CR of the bundle are loaded, and
// neither is recorded as a failed object.
func TestSimulatorLoadsCRDWithEmptyStringListMapKeyDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("starts an apiserver")
	}
	old := CRDEstablishTimeout
	CRDEstablishTimeout = 10 * time.Second
	t.Cleanup(func() { CRDEstablishTimeout = old })

	a := startSimAPIServer(t)
	bundle := t.TempDir()
	cluster := filepath.Join(bundle, "yamls", "cluster")
	writeYAML(t, filepath.Join(cluster, "apiextensions.k8s.io", "v1", "customresourcedefinitions.yaml"),
		listMapCRD(`                        default: "null"`+"\n", ""))
	writeYAML(t, filepath.Join(cluster, "example.k2.io", "v1", "issuers.yaml"), issuerCR)

	om, err := NewObjectManager(context.Background(), a.Config, bundle)
	require.NoError(t, err)
	require.NoError(t, om.CreateUnstructuredClusterObjects())

	var failed []string
	for _, f := range om.failedObjs {
		failed = append(failed, fmt.Sprintf("%s %s: %s", f.GVK, f.Name, f.Error))
	}
	assert.Empty(t, failed, "failed objects:\n%s", strings.Join(failed, "\n"))

	issuers := om.dc.Resource(schema.GroupVersionResource{Group: "example.k2.io", Version: "v1", Resource: "issuers"})
	got, err := issuers.Get(context.Background(), "letsencrypt", metav1.GetOptions{})
	require.NoError(t, err)
	items, _, _ := unstructured.NestedSlice(got.Object, "spec", "pullSecrets")
	assert.Len(t, items, 1)
}
