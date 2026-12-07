package collectors

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
)

// parseList parses raw as a collected list with redaction on (--redact).
func parseList(t *testing.T, raw, gv, kind string) map[string]interface{} {
	t.Helper()
	c := common{redact: true}
	parsed, err := c.toObjCommon([]byte(raw), gv, kind)
	require.NoError(t, err)
	require.NotNil(t, parsed)
	data, ok := parsed.Data().(map[string]interface{})
	require.True(t, ok)
	return data
}

func TestRedactSensitiveKeys(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"c"},"spec":{
		"password":"p1","adminPasswd":"p2","bearerToken":"t1","clientSecret":"s1","secretKey":"s2",
		"accessKey":"a1","privateKey":"k1","apiKey":"k2","credentials":"c1","userData":"#cloud-config",
		"secretName":"keep-me","tokenSecretRef":"keep-ref","credentialsNamespace":"keep-ns",
		"emptyToken":"","automountServiceAccountToken":true,
		"list":[{"token":"t2","name":"n"}]}}]}`
	item := firstItem(t, parseList(t, raw, "example.io/v1", "Thing"))
	spec := item["spec"].(map[string]interface{})

	for _, k := range []string{"password", "adminPasswd", "bearerToken", "clientSecret", "secretKey",
		"accessKey", "privateKey", "apiKey", "credentials", "userData"} {
		assert.Equal(t, RedactedValue, spec[k], k)
	}
	assert.Equal(t, "keep-me", spec["secretName"])
	assert.Equal(t, "keep-ref", spec["tokenSecretRef"])
	assert.Equal(t, "keep-ns", spec["credentialsNamespace"])
	assert.Equal(t, "null", spec["emptyToken"], "empty values carry no secret")
	assert.Equal(t, true, spec["automountServiceAccountToken"], "non-string values are left alone")

	entry := spec["list"].([]interface{})[0].(map[string]interface{})
	assert.Equal(t, RedactedValue, entry["token"])
	assert.Equal(t, "n", entry["name"])
}

func TestRedactPayloadFields(t *testing.T) {
	cases := []struct {
		gv, kind, raw string
		check         func(t *testing.T, spec map[string]interface{})
	}{
		{"helm.cattle.io/v1", "HelmChart", `{"items":[{"spec":{"chart":"c","valuesContent":"pass: x","set":{"a":"b"}}}]}`,
			func(t *testing.T, spec map[string]interface{}) {
				assert.Equal(t, RedactedValue, spec["valuesContent"])
				assert.NotContains(t, spec, "set")
				assert.Equal(t, "c", spec["chart"])
			}},
		{"helm.cattle.io/v1", "HelmChartConfig", `{"items":[{"spec":{"valuesContent":"x: y"}}]}`,
			func(t *testing.T, spec map[string]interface{}) {
				assert.Equal(t, RedactedValue, spec["valuesContent"])
			}},
		{"fleet.cattle.io/v1alpha1", "Bundle", `{"items":[{"spec":{"resources":[{"content":"kind: Secret"}],"targets":[{"name":"t"}]}}]}`,
			func(t *testing.T, spec map[string]interface{}) {
				assert.NotContains(t, spec, "resources")
				assert.Contains(t, spec, "targets")
			}},
		{"fleet.cattle.io/v1alpha1", "BundleDeployment", `{"items":[{"spec":{"options":{"helm":{"values":{"a":1},"releaseName":"r"}},"stagedOptions":{"helm":{"values":{"a":1}}}}}]}`,
			func(t *testing.T, spec map[string]interface{}) {
				helm := spec["options"].(map[string]interface{})["helm"].(map[string]interface{})
				assert.NotContains(t, helm, "values")
				assert.Equal(t, "r", helm["releaseName"])
				staged := spec["stagedOptions"].(map[string]interface{})["helm"].(map[string]interface{})
				assert.NotContains(t, staged, "values")
			}},
		{"catalog.cattle.io/v1", "App", `{"items":[{"spec":{"values":{"global":{"x":1}},"name":"a"}}]}`,
			func(t *testing.T, spec map[string]interface{}) {
				assert.NotContains(t, spec, "values")
				assert.Equal(t, "a", spec["name"])
			}},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			item := firstItem(t, parseList(t, tc.raw, tc.gv, tc.kind))
			tc.check(t, item["spec"].(map[string]interface{}))
		})
	}
}

func TestRedactPayloadFieldsOnlyForMatchingGroup(t *testing.T) {
	raw := `{"items":[{"spec":{"values":{"a":1}}}]}`
	item := firstItem(t, parseList(t, raw, "other.io/v1", "App"))
	assert.Contains(t, item["spec"], "values")
}

func TestRedactLastAppliedConfiguration(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"h","annotations":{
		"kubectl.kubernetes.io/last-applied-configuration":"{\"spec\":{\"valuesContent\":\"pw: hunter2\",\"password\":\"x\"}}"}},
		"spec":{"valuesContent":"pw: hunter2"}}]}`
	item := firstItem(t, parseList(t, raw, "helm.cattle.io/v1", "HelmChart"))
	ann := item["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	lac := ann["kubectl.kubernetes.io/last-applied-configuration"].(string)
	assert.NotContains(t, lac, "hunter2")
	assert.NotContains(t, lac, `"x"`)

	raw = `{"items":[{"metadata":{"name":"h","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"not json"}}}]}`
	item = firstItem(t, parseList(t, raw, "v1", "ConfigMap"))
	ann = item["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Equal(t, RedactedValue, ann["kubectl.kubernetes.io/last-applied-configuration"], "unparseable content fails closed")
}

func gzipBase64(t *testing.T, s string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write([]byte(s))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestRedactWranglerAppliedAnnotation(t *testing.T) {
	applied := gzipBase64(t, `{"spec":{"valuesContent":"password: hunter2"}}`)
	raw := `{"items":[{"metadata":{"name":"h","annotations":{
		"objectset.rio.cattle.io/applied":"` + applied + `",
		"other.io/encoded":"` + applied + `",
		"objectset.rio.cattle.io/id":"helm-chart-registration",
		"plain":"H4sI-not-really"}},"spec":{"chart":"c"}}]}`
	item := firstItem(t, parseList(t, raw, "helm.cattle.io/v1", "HelmChart"))
	ann := item["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Equal(t, RedactedValue, ann["objectset.rio.cattle.io/applied"])
	assert.Equal(t, RedactedValue, ann["other.io/encoded"], "any gzip+base64 object copy is masked")
	assert.Equal(t, "helm-chart-registration", ann["objectset.rio.cattle.io/id"])
	assert.Equal(t, "H4sI-not-really", ann["plain"])
}

func TestRedactEnvAndArgs(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"p"},"spec":{"containers":[{"name":"c",
		"env":[{"name":"SUPPORT_BUNDLE_ACCESS_TOKEN","value":"tok123"},{"name":"AWS_SECRET_ACCESS_KEY","value":"aws"},
			{"name":"DB_PASSWORD","value":"pw"},{"name":"LOG_LEVEL","value":"debug"},
			{"name":"TOKEN_FROM","valueFrom":{"secretKeyRef":{"name":"s","key":"k"}}}],
		"args":["--token=abc","--password","pw2","--debug","--api-key","--verbose","--set","a.b=1,c.password=x",
			"--set-string=global.cattle.token=y","sh -c 'curl --token=zzz https://u:p@h/x'","--kubeconfig=/etc/kube.conf"],
		"command":["helm_v3","install","--set","adminPassword=s3"]}]}}]}`
	item := firstItem(t, parseList(t, raw, "v1", "Pod"))
	c := item["spec"].(map[string]interface{})["containers"].([]interface{})[0].(map[string]interface{})

	env := map[string]interface{}{}
	for _, e := range c["env"].([]interface{}) {
		m := e.(map[string]interface{})
		env[m["name"].(string)] = m["value"]
	}
	assert.Equal(t, RedactedValue, env["SUPPORT_BUNDLE_ACCESS_TOKEN"])
	assert.Equal(t, RedactedValue, env["AWS_SECRET_ACCESS_KEY"])
	assert.Equal(t, RedactedValue, env["DB_PASSWORD"])
	assert.Equal(t, "debug", env["LOG_LEVEL"])
	assert.Nil(t, env["TOKEN_FROM"], "valueFrom entries have no value to mask")

	assert.Equal(t, []interface{}{"--token=***", "--password", "***", "--debug", "--api-key", "--verbose", "--set", "a.b=1,c.password=***",
		"--set-string=global.cattle.token=***", "sh -c 'curl --token=*** https://***:***@h/x'", "--kubeconfig=/etc/kube.conf"}, c["args"])
	assert.Equal(t, []interface{}{"helm_v3", "install", "--set", "adminPassword=***"}, c["command"])
}

func TestRedactMissedCredentialFields(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"c"},"spec":{
		"userDataBase64":"I2Nsb3VkLWNvbmZpZw==","kubeconfigContent":"apiVersion: v1\nclusters: []",
		"kubeConfig":"apiVersion: v1\nusers: []","sshKey":"-----BEGIN","rootPass":"r","authEncodedJson":"e30=",
		"cloud-provider-config":"[Global]\nsecret=x","cloudProviderConfigPath":"/etc/cloud.conf",
		"rkeConfig":{"additionalManifest":"kind: Secret","machineGlobalConfig":{"cloud-provider-config":"/etc/rancher/cloud.conf"}},
		"url":"https://admin:hunter2@registry.example.com/v2","plain":"https://registry.example.com/v2"}}]}`
	item := firstItem(t, parseList(t, raw, "provisioning.cattle.io/v1", "Cluster"))
	spec := item["spec"].(map[string]interface{})
	for _, k := range []string{"userDataBase64", "kubeconfigContent", "kubeConfig", "sshKey", "rootPass", "authEncodedJson", "cloud-provider-config"} {
		assert.Equal(t, RedactedValue, spec[k], k)
	}
	assert.Equal(t, "/etc/cloud.conf", spec["cloudProviderConfigPath"])
	rke := spec["rkeConfig"].(map[string]interface{})
	assert.Equal(t, RedactedValue, rke["additionalManifest"])
	assert.Equal(t, "/etc/rancher/cloud.conf", rke["machineGlobalConfig"].(map[string]interface{})["cloud-provider-config"], "a path is kept")
	assert.Equal(t, "https://***:***@registry.example.com/v2", spec["url"])
	assert.Equal(t, "https://registry.example.com/v2", spec["plain"])
}

func TestRedactFleetHelmValues(t *testing.T) {
	raw := `{"items":[{"spec":{"helm":{"values":{"pw":"x"},"releaseName":"r"},
		"targets":[{"name":"a","helm":{"values":{"pw":"y"}}},{"name":"b"}]}}]}`
	spec := firstItem(t, parseList(t, raw, "fleet.cattle.io/v1alpha1", "Bundle"))["spec"].(map[string]interface{})
	assert.NotContains(t, spec["helm"], "values")
	assert.Equal(t, "r", spec["helm"].(map[string]interface{})["releaseName"])
	tgt := spec["targets"].([]interface{})
	assert.NotContains(t, tgt[0].(map[string]interface{})["helm"], "values")
	assert.Equal(t, "b", tgt[1].(map[string]interface{})["name"])

	raw = `{"items":[{"spec":{"helm":{"values":{"pw":"x"},"chart":"c"}}}]}`
	spec = firstItem(t, parseList(t, raw, "fleet.cattle.io/v1alpha1", "HelmOp"))["spec"].(map[string]interface{})
	assert.NotContains(t, spec["helm"], "values")
	assert.Equal(t, "c", spec["helm"].(map[string]interface{})["chart"])
}

func TestSecretReferencesAreKept(t *testing.T) {
	raw := `{"items":[{"metadata":{"name":"c","annotations":{
		"nginx.ingress.kubernetes.io/auth-secret":"ingress-ns/basic-auth"}},"spec":{
		"credentialSecret":"cattle-global-data:cc-abcde","kubeConfigSecret":"my-cluster-kubeconfig",
		"serviceAccountTokenSecret":"cluster-sa-token","cloudCredentialSecretName":"cattle-global-data:cc-x",
		"clientSecret":"0123456789abcdef0123456789abcdef01","webhookSecret":"s3cr3t",
		"uuidSecret":"6d018bc3-13ba-4938-a816-f4967d2226d3","kubeConfig":"local-kubeconfig"}}]}`
	item := firstItem(t, parseList(t, raw, "management.cattle.io/v3", "Cluster"))
	spec := item["spec"].(map[string]interface{})
	assert.Equal(t, "cattle-global-data:cc-abcde", spec["credentialSecret"])
	assert.Equal(t, "my-cluster-kubeconfig", spec["kubeConfigSecret"])
	assert.Equal(t, "cluster-sa-token", spec["serviceAccountTokenSecret"])
	assert.Equal(t, "cattle-global-data:cc-x", spec["cloudCredentialSecretName"])
	assert.Equal(t, "local-kubeconfig", spec["kubeConfig"], "a name, not kubeconfig content")
	assert.Equal(t, RedactedValue, spec["clientSecret"], "random-looking values are masked")
	assert.Equal(t, RedactedValue, spec["webhookSecret"], "a value without separator is masked")
	assert.Equal(t, RedactedValue, spec["uuidSecret"])
	ann := item["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Equal(t, "ingress-ns/basic-auth", ann["nginx.ingress.kubernetes.io/auth-secret"])
}

func TestSecretDataStillFiltered(t *testing.T) {
	raw := `{"items":[{"type":"rke.cattle.io/machine-plan","data":{"plan":"c2VjcmV0","applied-output":"b2s="}}]}`
	item := firstItem(t, parseList(t, raw, "v1", "Secret"))
	data := item["data"].(map[string]interface{})
	assert.NotContains(t, data, "plan")
	assert.Equal(t, "b2s=", data["applied-output"])
}

// Without --redact the collected objects keep their values: redaction is
// opt-in.
func TestToObjCommonWithoutRedactKeepsValues(t *testing.T) {
	pw := "Hunter" + "2pw"
	raw := `{"items":[{"metadata":{"name":"p","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{\"password\":\"` + pw + `\"}"}},
		"spec":{"containers":[{"name":"c","env":[{"name":"DB_PASSWORD","value":"` + pw + `"}],"args":["--token=` + pw + `"]}]}}]}`
	parsed, err := (common{}).toObjCommon([]byte(raw), "v1", "Pod")
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, yaml.NewEncoder(&buf).Encode(parsed.Data()))
	assert.Equal(t, 3, bytes.Count(buf.Bytes(), []byte(pw)), buf.String())
	assert.NotContains(t, buf.String(), RedactedValue)

	parsed, err = (common{redact: true}).toObjCommon([]byte(raw), "v1", "Pod")
	require.NoError(t, err)
	buf.Reset()
	require.NoError(t, yaml.NewEncoder(&buf).Encode(parsed.Data()))
	assert.NotContains(t, buf.String(), pw)
}
