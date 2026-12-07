package collectors

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
)

// RedactedValue replaces sensitive string values in collected objects.
const RedactedValue = "***"

// sensitiveKeySuffixes are matched against the normalized key (lower case,
// letters and digits only), so client_secret, client-secret and clientSecret
// all match "secret".
var sensitiveKeySuffixes = []string{
	"password", "passwd", "token", "secret", "secretkey", "secretaccesskey",
	"accesskey", "privatekey", "apikey", "credentials", "credential", "userdata",
	"userdatabase64", "additionalmanifest", "kubeconfigcontent", "kubeconfig",
	"sshkey", "rootpass", "authencodedjson", "cloudproviderconfig",
	"passphrase", "accountkey", "encryptionkey", "connectionstring",
	"cloudconfig", "cloudinit", "htpasswd", "dockerconfigjson", "dockercfg",
	"clientkeydata", "pwd", "sshkeycontents", "customdata",
}

// sensitiveKeysExact are credential keys only as a whole key: "auth" of a
// docker config, but not oauth or basicAuth (which hold settings).
var sensitiveKeysExact = []string{"auth"}

// benignKeyPrefixes mark keys that hold a digest of a credential, not the
// credential: the checksum/secret annotation of helm charts.
var benignKeyPrefixes = []string{"checksum"}

// sensitiveKeyWords are matched anywhere in the normalized key
// (dbPasswordEncrypted, passwordForAdmin), except when the key ends with a
// benignKeySuffix: passwordPolicy, passwordMinLength, secretRotationTTL.
var sensitiveKeyWords = []string{"password", "passwd", "passphrase"}

var benignKeySuffixes = []string{
	"policy", "ttl", "length", "minlength", "maxlength", "file", "path", "dir",
	"enabled", "enable", "mode", "type", "algorithm", "expiry", "expiration",
	"age", "required", "changed", "reset", "field", "format", "seconds",
	"minutes", "hours", "days", "count", "id", "fields", "hints", "aliases",
}

// fieldListAnnotations hold the names of credential fields (NodeDriver and
// KontainerDriver annotations), never their values; they are not masked.
var fieldListAnnotations = map[string]bool{
	"passwordFields": true, "privateCredentialFields": true, "publicCredentialFields": true,
	"optionalCredentialFields": true, "file-to-field-aliases": true, "ui-field-hints": true,
}

// refCapableSuffixes mark sensitive keys that frequently hold a reference
// instead of the secret itself: credentialSecret: cattle-global-data:cc-x,
// kubeConfigSecret: my-cluster-kubeconfig, nginx.../auth-secret: ns/name,
// cloud-provider-config: /etc/cloud.conf. A value that looks like such a
// reference is kept.
var refCapableSuffixes = []string{"secret", "kubeconfig", "cloudproviderconfig", "cloudconfig", "credential"}

// referenceKeySuffixes mark keys that name or reference a secret rather than
// holding one, e.g. secretName, tokenSecretRef, credentialsNamespace.
var referenceKeySuffixes = []string{"name", "ref", "namespace", "names", "refs"}

func normalizeKey(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(key) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// keyClass reports whether a key holds a credential, and whether it may hold
// a reference to one instead.
func keyClass(key string) (sensitive, refCapable bool) {
	k := normalizeKey(key)
	for _, p := range benignKeyPrefixes {
		if strings.HasPrefix(k, p) {
			return false, false
		}
	}
	for _, s := range referenceKeySuffixes {
		if strings.HasSuffix(k, s) {
			return false, false
		}
	}
	for _, s := range sensitiveKeySuffixes {
		if strings.HasSuffix(k, s) {
			sensitive = true
			break
		}
	}
	for _, x := range sensitiveKeysExact {
		if k == x {
			sensitive = true
		}
	}
	if !sensitive {
		// DB_PASS, smtp-pass: the bare suffix "pass" would also hit bypass
		lk := strings.ToLower(key)
		sensitive = lk == "pass" || strings.HasSuffix(lk, "_pass") || strings.HasSuffix(lk, "-pass") || strings.HasSuffix(lk, ".pass")
	}
	if !sensitive && !hasAnySuffix(k, benignKeySuffixes) {
		for _, w := range sensitiveKeyWords {
			if strings.Contains(k, w) {
				sensitive = true
				break
			}
		}
	}
	if !sensitive {
		return false, false
	}
	for _, s := range refCapableSuffixes {
		if strings.HasSuffix(k, s) {
			return true, true
		}
	}
	return true, false
}

func hasAnySuffix(s string, suffixes []string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

func isSensitiveKey(key string) bool {
	s, _ := keyClass(key)
	return s
}

var (
	// optional "namespace:" or "namespace/" prefix, then a DNS-1123 subdomain
	refRE     = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?[:/])?[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	uuidRE    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	longRunRE = regexp.MustCompile(`[a-z0-9]{32,}`)
	pathRE    = regexp.MustCompile(`^/[^\s]*$`)
	urlCredRE = regexp.MustCompile(`(://)[^/@\s:]*:[^/@\s]+@`)
)

// looksLikeRef reports whether v is a resource reference or a file path,
// not a credential: a DNS-1123 name (optionally namespace-qualified) with a
// separator, that is neither a UUID nor contains a long random-looking run.
func looksLikeRef(v string) bool {
	if pathRE.MatchString(v) {
		return true
	}
	if len(v) > 253 || !refRE.MatchString(v) || !strings.ContainsAny(v, "-.:/") {
		return false
	}
	return !uuidRE.MatchString(v) && !longRunRE.MatchString(v)
}

func scrubURLCredentials(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	return urlCredRE.ReplaceAllString(s, "${1}***:***@")
}

// shortNumberRE: counts and flags (0, 1, 30), not PINs.
var shortNumberRE = regexp.MustCompile(`^[0-9]{1,3}$`)

// notACredential reports values that cannot be a credential whatever the
// key: booleans and short numbers (no-default-sa-token: "true").
func notACredential(v string) bool {
	switch strings.ToLower(v) {
	case "true", "false", "yes", "no", "on", "off", "none":
		return true
	}
	return shortNumberRE.MatchString(v)
}

// redactString returns the value to write for key: value.
func redactString(key, value string) string {
	sensitive, refCapable := keyClass(key)
	if !sensitive || value == "" || value == nullPlaceholder || value == RedactedValue || notACredential(value) {
		return scrubURLCredentials(value)
	}
	if refCapable && looksLikeRef(value) {
		return value
	}
	return RedactedValue
}

// payloadField is a field of a known kind that carries opaque user payload
// (helm values, rendered manifests) which commonly embeds credentials. A path
// element "[]" walks every item of a list.
type payloadField struct {
	group string
	kind  string
	path  []string
}

var payloadFields = []payloadField{
	{"helm.cattle.io", "HelmChart", []string{"spec", "valuesContent"}},
	{"helm.cattle.io", "HelmChart", []string{"spec", "set"}},
	{"helm.cattle.io", "HelmChartConfig", []string{"spec", "valuesContent"}},
	{"fleet.cattle.io", "Bundle", []string{"spec", "resources"}},
	{"fleet.cattle.io", "Bundle", []string{"spec", "helm", "values"}},
	{"fleet.cattle.io", "Bundle", []string{"spec", "targets", "[]", "helm", "values"}},
	{"fleet.cattle.io", "BundleDeployment", []string{"spec", "options", "helm", "values"}},
	{"fleet.cattle.io", "BundleDeployment", []string{"spec", "stagedOptions", "helm", "values"}},
	{"fleet.cattle.io", "HelmOp", []string{"spec", "helm", "values"}},
	{"catalog.cattle.io", "App", []string{"spec", "values"}},
	{"catalog.cattle.io", "App", []string{"spec", "chart", "values"}},
	// rendered NOTES.txt, which often prints generated passwords in prose
	{"catalog.cattle.io", "App", []string{"spec", "info", "notes"}},
}

const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// wranglerAppliedPrefix: wrangler's apply stores the applied object as
// gzip+base64 in objectset.rio.cattle.io/applied, bypassing field redaction.
const wranglerAppliedPrefix = "objectset.rio.cattle.io/"

// redactObject removes credentials from a single collected object in place.
func redactObject(obj map[string]interface{}, groupVersion, kind string) {
	group := groupOf(groupVersion)
	for _, f := range payloadFields {
		if f.group == group && f.kind == kind {
			stripPath(obj, f.path)
		}
	}

	if md, ok := obj["metadata"].(map[string]interface{}); ok {
		if ann, ok := md["annotations"].(map[string]interface{}); ok {
			redactAnnotations(ann, groupVersion, kind)
		}
	}

	// CRD schemas hold no credentials, and free-text masking would rewrite
	// their descriptions ("token: the ..."); only annotations are redacted.
	if group == "apiextensions.k8s.io" {
		return
	}
	redactValue(obj, "")
}

func redactAnnotations(ann map[string]interface{}, groupVersion, kind string) {
	for k, v := range ann {
		s, ok := v.(string)
		if !ok || s == "" || s == nullPlaceholder {
			continue
		}
		switch {
		case k == lastAppliedAnnotation:
			ann[k] = redactJSONString(s, groupVersion, kind)
		case strings.HasPrefix(k, wranglerAppliedPrefix) && strings.HasSuffix(k, "applied"):
			ann[k] = RedactedValue
		case isGzipBase64(s):
			// any other encoded copy of an object
			ann[k] = RedactedValue
		}
	}
}

// isGzipBase64 reports whether s is base64 encoded gzip data.
func isGzipBase64(s string) bool {
	if len(s) < 16 || !strings.HasPrefix(s, "H4sI") {
		return false
	}
	head := s
	if len(head) > 64 {
		head = head[:64]
	}
	head = head[:len(head)/4*4]
	b, err := base64.StdEncoding.DecodeString(head)
	return err == nil && len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b
}

// stripPath replaces the value at path: strings are masked, other values are
// removed so CRD schemas (objects, arrays) still validate in the simulator.
func stripPath(obj map[string]interface{}, path []string) {
	if len(path) == 0 {
		return
	}
	p := path[0]
	v, ok := obj[p]
	if !ok {
		return
	}
	if len(path) == 1 {
		if _, isString := v.(string); isString {
			obj[p] = RedactedValue
		} else {
			delete(obj, p)
		}
		return
	}
	if path[1] == "[]" {
		items, ok := v.([]interface{})
		if !ok {
			return
		}
		for _, it := range items {
			if m, ok := it.(map[string]interface{}); ok {
				stripPath(m, path[2:])
			}
		}
		return
	}
	if next, ok := v.(map[string]interface{}); ok {
		stripPath(next, path[1:])
	}
}

func redactValue(v interface{}, key string) {
	switch t := v.(type) {
	case map[string]interface{}:
		// labels are short names, never credentials
		if key == "labels" {
			return
		}
		redactEnvEntry(t)
		for k, val := range t {
			if key == "annotations" && fieldListAnnotations[k] {
				continue
			}
			switch tv := val.(type) {
			case string:
				t[k] = MaskText(redactString(k, tv))
			case []interface{}:
				if k == "args" || k == "command" {
					redactArgs(tv)
				}
				redactValue(tv, k)
			default:
				redactValue(val, k)
			}
		}
	case []interface{}:
		for i, val := range t {
			if s, ok := val.(string); ok {
				t[i] = MaskText(s)
				continue
			}
			redactValue(val, key)
		}
	}
}

// redactEnvEntry masks {name: SOME_TOKEN, value: x} entries (container env,
// helm-controller env, ...) whose name is a credential key.
func redactEnvEntry(m map[string]interface{}) {
	name, ok := m["name"].(string)
	if !ok {
		return
	}
	value, ok := m["value"].(string)
	if !ok {
		return
	}
	m["value"] = redactString(name, value)
}

var helmSetFlags = map[string]bool{"set": true, "set-string": true, "set-file": true, "set-json": true, "set-literal": true}

// redactArgs masks credentials in container args/command lists:
// --password=x, a value following a bare --password flag, the values of
// helm --set k=v pairs (keys are kept), and credentials inside shell strings.
func redactArgs(items []interface{}) {
	maskNext, setNext := false, false
	for i, it := range items {
		s, ok := it.(string)
		if !ok {
			maskNext, setNext = false, false
			continue
		}
		isFlag := strings.HasPrefix(s, "-")
		if maskNext && !isFlag {
			items[i] = RedactedValue
			maskNext = false
			continue
		}
		if setNext && !isFlag {
			items[i] = maskSetPairs(s)
			setNext = false
			continue
		}
		maskNext, setNext = false, false
		if isFlag {
			flag := strings.TrimLeft(s, "-")
			name, val, hasEq := strings.Cut(flag, "=")
			prefix := s[:len(s)-len(val)]
			if helmSetFlags[name] {
				if hasEq {
					items[i] = prefix + maskSetPairs(val)
				} else {
					setNext = true
				}
				continue
			}
			if isSensitiveKey(name) {
				if !hasEq {
					maskNext = true
				} else if val != "" {
					// paths and resource names stay (--kubeconfig=/etc/x)
					items[i] = prefix + redactString(name, val)
				}
				continue
			}
		}
		items[i] = MaskText(s)
	}
}

// maskSetPairs masks the values of credential keys in a helm
// "k1=v1,k2=v2" value; other values go through the free-text masks (URL
// credentials). Empty values stay empty.
func maskSetPairs(s string) string {
	pairs := strings.Split(s, ",")
	for i, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || v == "" {
			continue
		}
		if isSensitiveKey(k) && !notACredential(v) {
			pairs[i] = k + "=" + RedactedValue
		} else {
			pairs[i] = k + "=" + MaskText(v)
		}
	}
	return strings.Join(pairs, ",")
}

// redactJSONString redacts an embedded JSON object (e.g. last-applied
// configuration). Unparseable content is replaced entirely, failing closed.
func redactJSONString(s, groupVersion, kind string) string {
	var inner map[string]interface{}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&inner); err != nil {
		return RedactedValue
	}
	redactObject(inner, groupVersion, kind)
	out, err := json.Marshal(inner)
	if err != nil {
		return RedactedValue
	}
	return string(out)
}
