package collectors

import (
	"bytes"
	"encoding/json"
	"strings"
)

// nullPlaceholder keeps the historical bundle format: empty or null map values
// are written as the string "null", which the simulator strips again on load.
const nullPlaceholder = "null"

// decodeAndNormalize parses a JSON list returned by the API server and
// normalizes it for the bundle:
//   - numbers keep their integer form (no 1.2e+08 floats in the YAML),
//   - null or "" map values become "null" (the format the simulator expects),
//     except "" inside free-form string maps (labels, annotations, data) where
//     an empty value is meaningful, e.g. node-role.kubernetes.io/control-plane: "".
//   - array items and string contents are never rewritten,
//   - CustomResourceDefinitions (keepEmpty) keep "" values: a schema's
//     `default: ""` is meaningful (a list-map key must be defaulted or
//     required) and would be lost as "null".
func decodeAndNormalize(b []byte, keepEmpty bool) (interface{}, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v interface{}
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return normalizeValue(v, "", keepEmpty), nil
}

// keepsEmptyStrings reports whether objects of group keep "" map values.
func keepsEmptyStrings(groupVersion string) bool {
	return groupOf(groupVersion) == "apiextensions.k8s.io"
}

// freeFormMaps are maps whose values are opaque user strings.
var freeFormMaps = map[string]bool{
	"labels":       true,
	"annotations":  true,
	"data":         true,
	"stringData":   true,
	"binaryData":   true,
	"nodeSelector": true,
	"matchLabels":  true,
}

func normalizeValue(v interface{}, parentKey string, keepEmpty bool) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		keep := keepEmpty || freeFormMaps[parentKey]
		for k, val := range t {
			if val == nil || (!keep && val == "") {
				t[k] = nullPlaceholder
				continue
			}
			t[k] = normalizeValue(val, k, keepEmpty)
		}
		return t
	case []interface{}:
		for i, val := range t {
			if val == nil {
				continue
			}
			t[i] = normalizeValue(val, "", keepEmpty)
		}
		return t
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	default:
		return v
	}
}

func groupOf(groupVersion string) string {
	if i := strings.Index(groupVersion, "/"); i >= 0 {
		return groupVersion[:i]
	}
	return ""
}
