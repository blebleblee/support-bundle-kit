package collectors

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
)

// parseObjects parses raw as a collected list, without redaction.
func parseObjects(t *testing.T, raw, gv, kind string) map[string]interface{} {
	t.Helper()
	parsed, err := (common{}).toObjCommon([]byte(raw), gv, kind)
	require.NoError(t, err)
	require.NotNil(t, parsed)
	data, ok := parsed.Data().(map[string]interface{})
	require.True(t, ok)
	return data
}

func firstItem(t *testing.T, list map[string]interface{}) map[string]interface{} {
	t.Helper()
	items, ok := list["items"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, items)
	item, ok := items[0].(map[string]interface{})
	require.True(t, ok)
	return item
}

func TestToObjCommonKeepsArrayItemsAndEscapedQuotes(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"r"},"rules":[{"apiGroups":[""],"resources":["pods"],"verbs":["get"]}],
		"spec":{"args":["--foo=\"bar\"",""]}}]}`
	item := firstItem(t, parseObjects(t, raw, "rbac.authorization.k8s.io/v1", "ClusterRole"))

	rules := item["rules"].([]interface{})
	rule := rules[0].(map[string]interface{})
	assert.Equal(t, []interface{}{""}, rule["apiGroups"], "core API group must stay an empty string")

	args := item["spec"].(map[string]interface{})["args"].([]interface{})
	assert.Equal(t, `--foo="bar"`, args[0])
	assert.Equal(t, "", args[1])

	assert.Equal(t, "rbac.authorization.k8s.io/v1", item["apiVersion"])
	assert.Equal(t, "ClusterRole", item["kind"])
}

func TestToObjCommonKeepsLargeIntegers(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"n"},"status":{"images":[{"sizeBytes":120000000}],"capacity":{"pods":110}}}]}`
	list := parseObjects(t, raw, "v1", "Node")

	var buf bytes.Buffer
	require.NoError(t, yaml.NewEncoder(&buf).Encode(list))
	out := buf.String()
	assert.Contains(t, out, "sizeBytes: 120000000")
	assert.NotContains(t, out, "e+08")
}

func TestToObjCommonNullPlaceholderOnlyForMapValues(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"p","labels":{"node-role.kubernetes.io/control-plane":""},
		"annotations":{"empty":""}},"spec":{"nested":{"emptyString":"","nullValue":null,"kept":"x"}},
		"data":{"k":""}}]}`
	item := firstItem(t, parseObjects(t, raw, "v1", "ConfigMap"))

	nested := item["spec"].(map[string]interface{})["nested"].(map[string]interface{})
	assert.Equal(t, "null", nested["emptyString"])
	assert.Equal(t, "null", nested["nullValue"])
	assert.Equal(t, "x", nested["kept"])

	md := item["metadata"].(map[string]interface{})
	assert.Equal(t, "", md["labels"].(map[string]interface{})["node-role.kubernetes.io/control-plane"],
		"empty label values are meaningful (node roles) and must survive")
	assert.Equal(t, "", md["annotations"].(map[string]interface{})["empty"])
	assert.Equal(t, "", item["data"].(map[string]interface{})["k"])

	raw = `{"items":[{"metadata":{"name":"p","annotations":{"n":null}}}]}`
	item = firstItem(t, parseObjects(t, raw, "v1", "ConfigMap"))
	ann := item["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Equal(t, "null", ann["n"], "null values keep the historical placeholder everywhere")
}

func TestToObjCommonEmptyListReturnsNil(t *testing.T) {
	c := common{}
	parsed, err := c.toObjCommon([]byte(`{"items":[]}`), "v1", "Pod")
	require.NoError(t, err)
	assert.Nil(t, parsed)
}

func TestToObjCommonRejectsInvalidJSON(t *testing.T) {
	c := common{}
	_, err := c.toObjCommon([]byte(`{"items":[`), "v1", "Pod")
	assert.Error(t, err)
}

// An empty string default in a CRD schema must not be written as the "null"
// placeholder, which the simulator deletes: the bundle keeps a value that
// loads back as "" (see simulator objects crd_listmap_test.go).
func TestCRDSchemaEmptyDefaultSurvivesNormalization(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"issuers.cert-manager.io"},"spec":{"versions":[{"name":"v1","schema":{"openAPIV3Schema":{
		"properties":{"imagePullSecrets":{"type":"array","x-kubernetes-list-type":"map","x-kubernetes-list-map-keys":["name"],
		"items":{"type":"object","properties":{"name":{"type":"string","default":""}}}}}}}}]}}]}`
	item := firstItem(t, parseObjects(t, raw, "apiextensions.k8s.io/v1", "CustomResourceDefinition"))
	out, err := yaml.Marshal(item)
	require.NoError(t, err)
	assert.Contains(t, string(out), `default: ""`, "the schema default must stay an empty string:\n%s", out)
}
