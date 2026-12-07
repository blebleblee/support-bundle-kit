package objects

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// jobCleanup performs job specific cleanup
func jobCleanup(obj *unstructured.Unstructured) error {
	labels := obj.GetLabels()
	copyKeyValue(labels, "controller-uid", simLabelPrefix+"controller-uid")
	obj.SetLabels(labels)

	unstructured.RemoveNestedField(obj.Object, "spec", "template", "metadata", "labels")
	unstructured.RemoveNestedField(obj.Object, "spec", "selector")
	return nil
}

// copyKeyValue is a helper function to copy a kv and create a new kv in the map with new key but same value. Needed to help maintain resource versions when needed
func copyKeyValue(obj map[string]string, key string, newKey string) {
	v, ok := obj[key]
	if ok {
		obj[newKey] = v
		delete(obj, key)
	}
}

// cleans the apiService to point to no-where
func apiServiceCleanup(obj *unstructured.Unstructured) error {
	unstructured.RemoveNestedField(obj.Object, "spec", "service")
	unstructured.RemoveNestedField(obj.Object, "spec", "caBundle")
	unstructured.RemoveNestedField(obj.Object, "spec", "insecureSkipTLSVerify")
	return nil
}

// loadBalancerCleanup will cleanup loadbalancer.harvesterhci.io objects
// the backend name is not a mandatory object, however a value of "null" is cleaned up
// this cleanup method adds it back
func loadBalancerCleanup(obj *unstructured.Unstructured) error {
	listeners, ok, err := unstructured.NestedFieldCopy(obj.Object, "spec", "listeners")
	if err != nil {
		return fmt.Errorf("unable to fetch listeners from the object %v", err)
	}

	// no listeners defined.. nothing to do
	if !ok {
		return nil
	}

	var patchedListeners []interface{}
	listenerList, ok := listeners.([]interface{})
	if !ok {
		return fmt.Errorf("unable to assert listeners interface as []interface{}")
	}

	for _, v := range listenerList {
		listenerMap, ok := v.(map[string]interface{})
		if !ok {
			return fmt.Errorf("unable to assert listener into a map[string]interface{}")
		}

		_, ok = listenerMap["name"]
		if !ok {
			listenerMap["name"] = "null"
		}

		patchedListeners = append(patchedListeners, listenerMap)
	}

	// patch the object with updated values
	return unstructured.SetNestedField(obj.Object, patchedListeners, "spec", "listeners")
}

// blockDevices cleanup will cleanup objects with invalid mountPoint details
// some examples have mountPoint as "null" and this gets removed, which breaks
// crd validation. this method as a simple work around introduces it back
func blockDevicesCleanup(obj *unstructured.Unstructured) error {
	err := cleanupDeviceOrStatus(obj, "spec", "fileSystem", "mountPoint")
	if err != nil {
		return err
	}

	err = cleanupDeviceOrStatus(obj, "status", "deviceStatus", "fileSystem", "mountPoint")
	if err != nil {
		return err
	}
	return cleanupDeviceOrStatus(obj, "status", "deviceStatus", "fileSystem", "type")
}

func cleanupDeviceOrStatus(obj *unstructured.Unstructured, fields ...string) error {
	fieldValue := strings.Join(fields, ".")
	_, ok, err := unstructured.NestedString(obj.Object, fields...)

	if err != nil {

		return fmt.Errorf("unable to fetch fields %s from object %v", fieldValue, err)
	}

	if !ok {
		return unstructured.SetNestedField(obj.Object, "null", fields...)
	}

	return nil
}

// cleanupSecret is needed to clean up secrets which have no data
// and are represented as a string rather than a map[string]string
func cleanupSecret(obj *unstructured.Unstructured) error {
	unstructured.RemoveNestedField(obj.Object, "metadata", "managedFields")
	return nil
}

// eventStringFields are top-level Event fields that must be strings. A real
// null in the bundle (e.g. eventTime: null) is treated as missing.
var eventStringFields = []string{
	"eventTime", "firstTimestamp", "lastTimestamp", "reportingComponent",
	"reportingController", "reportingInstance", "action", "reason",
	"deprecatedFirstTimestamp", "deprecatedLastTimestamp",
}

func hasStringValue(obj *unstructured.Unstructured, field string) bool {
	s, ok := obj.Object[field].(string)
	return ok && s != "" && s != "null"
}

// cleanupEvent makes collected Events acceptable to the apiserver while
// keeping their debugging data.
//
// Core v1 Events are created with the lenient legacy validation: an Event
// without eventTime only needs consistent namespaces, so count,
// firstTimestamp, lastTimestamp and source are kept as collected. Only an
// Event with neither eventTime nor first/last timestamps gets an eventTime
// (from creationTimestamp), and any Event with an eventTime gets the
// reporting fields validation then requires.
//
// events.k8s.io Events use the strict validation, which rejects the
// deprecated* fields, so those are removed there.
func cleanupEvent(obj *unstructured.Unstructured) error {
	for _, f := range eventStringFields {
		if v, found := obj.Object[f]; found {
			if _, isString := v.(string); !isString {
				delete(obj.Object, f)
			}
		}
	}

	isEventsAPI := obj.GroupVersionKind().Group == "events.k8s.io"
	if isEventsAPI {
		unstructured.RemoveNestedField(obj.Object, "deprecatedFirstTimestamp")
		unstructured.RemoveNestedField(obj.Object, "deprecatedLastTimestamp")
		unstructured.RemoveNestedField(obj.Object, "deprecatedCount")
		unstructured.RemoveNestedField(obj.Object, "deprecatedSource")
	}
	// series must satisfy extra invariants (count >= 2, lastObservedTime) that
	// collected data does not always meet; count and timestamps carry the same
	// information for core Events.
	unstructured.RemoveNestedField(obj.Object, "series")

	hasLegacyTime := !isEventsAPI && (hasStringValue(obj, "firstTimestamp") || hasStringValue(obj, "lastTimestamp"))
	if !hasStringValue(obj, "eventTime") && !hasLegacyTime {
		delete(obj.Object, "eventTime")
		tmpTime := time.Now()
		if creationTimeStamp, ok, _ := unstructured.NestedString(obj.Object, "metadata", "creationTimestamp"); ok {
			if parsed, err := time.Parse(time.RFC3339, creationTimeStamp); err == nil {
				tmpTime = parsed
			}
		}
		obj.Object["eventTime"] = tmpTime.Format(metav1.RFC3339Micro)
	}

	if !hasStringValue(obj, "eventTime") {
		// legacy core Event: nothing else is required
		delete(obj.Object, "eventTime")
		return nil
	}

	// validation requires these whenever eventTime is set; core v1 Events
	// call the reporter reportingComponent, events.k8s.io reportingController
	reporterField := "reportingComponent"
	if isEventsAPI {
		reporterField = "reportingController"
	}
	for _, f := range []string{reporterField, "reportingInstance", "action", "reason"} {
		if err := checkAndSetDefaultValue(obj, []string{f}, "sim-generated"); err != nil {
			return err
		}
	}
	return nil
}

func checkAndSetDefaultValue(obj *unstructured.Unstructured, field []string, defaultVal string) error {
	val, ok, err := unstructured.NestedString(obj.Object, field...)
	if err != nil {
		return err
	}

	if !ok || val == "" {
		val = defaultVal
		return unstructured.SetNestedField(obj.Object, val, field...)
	}

	return nil
}

// cleanupIngress will try and convert extensions/v1beta1 or networking.k8s.io/v1beta1 ingress objects into networking.k8s.io/v1
// support-bundle-kit now runs k8s v1.23 wher the older ingress versions are deprecated
// changes include:
// spec.backend is renamed to spec.defaultBackend
// The backend serviceName field is renamed to service.name
// Numeric backend servicePort fields are renamed to service.port.number
// String backend servicePort fields are renamed to service.port.name
// pathType is now required for each specified path. Options are Prefix, Exact, and ImplementationSpecific. To match the undefined v1beta1 behavior, use ImplementationSpecific.

func cleanupIngress(obj *unstructured.Unstructured) error {
	if obj.GetAPIVersion() == "extensions/v1beta1" {
		obj.SetAPIVersion("networking.k8s.io/v1")
		o, ok, err := unstructured.NestedSlice(obj.Object, "spec", "rules")
		if err != nil {
			return err
		}

		if ok {
			for vc, v := range o {
				vMap, assertOK := v.(map[string]interface{})
				if !assertOK {
					return fmt.Errorf("unable to assert rules into a map")
				}
				paths, pok, err := unstructured.NestedSlice(vMap, "http", "paths")
				if err != nil {
					return err
				}
				if pok {
					for i, p := range paths {
						pMap, assertOK := p.(map[string]interface{})
						if !assertOK {
							return fmt.Errorf("unable to assert paths to map")
						}
						serviceName, _, err := unstructured.NestedString(pMap, "backend", "serviceName")
						if err != nil {
							return err
						}
						servicePort, _, err := unstructured.NestedInt64(pMap, "backend", "servicePort")
						if err != nil {
							return err
						}
						// delete and re-add backend info
						newBackendMap := map[string]interface{}{
							"service": map[string]interface{}{
								"name": serviceName,
								"port": map[string]interface{}{
									"number": servicePort,
								},
							},
						}
						delete(pMap, "backend")
						err = unstructured.SetNestedField(pMap, newBackendMap, "backend")
						if err != nil {
							return err
						}
						paths[i] = pMap
					}
				}
				err = unstructured.SetNestedSlice(vMap, paths, "http", "paths")
				if err != nil {
					return err
				}
				o[vc] = vMap
			}
		}
		return unstructured.SetNestedSlice(obj.Object, o, "spec", "rules")
	}

	return nil
}

// cleanupCRDConversion will cleanup CRDs by removing .spec.conversion
// this is not needed as the object conversion has already been performed in the
// source cluster
func cleanupCRDConversion(obj *unstructured.Unstructured) error {
	unstructured.RemoveNestedField(obj.Object, "spec", "conversion")
	return nil
}

// cleanupCRD prepares an exported CRD for the simulator's apiserver.
func cleanupCRD(obj *unstructured.Unstructured) error {
	if err := cleanupCRDConversion(obj); err != nil {
		return err
	}
	versions, ok, err := unstructured.NestedSlice(obj.Object, "spec", "versions")
	if err != nil || !ok {
		return err
	}
	for _, v := range versions {
		if vm, ok := v.(map[string]interface{}); ok {
			defaultListMapKeys(vm["schema"])
		}
	}
	return unstructured.SetNestedSlice(obj.Object, versions, "spec", "versions")
}

// defaultListMapKeys gives every x-kubernetes-list-map-keys property that is
// neither required nor defaulted the zero value of its type as default.
// The apiserver rejects such a key, and older bundles lost `default: ""`:
// the collector wrote it as the "null" placeholder, which cleanupObjects
// removes (cert-manager's imagePullSecrets, for example).
func defaultListMapKeys(v interface{}) {
	switch t := v.(type) {
	case map[string]interface{}:
		if keys, ok := t["x-kubernetes-list-map-keys"].([]interface{}); ok {
			if items, ok := t["items"].(map[string]interface{}); ok {
				defaultKeys(items, keys)
			}
		}
		for _, val := range t {
			defaultListMapKeys(val)
		}
	case []interface{}:
		for _, val := range t {
			defaultListMapKeys(val)
		}
	}
}

func defaultKeys(items map[string]interface{}, keys []interface{}) {
	props, ok := items["properties"].(map[string]interface{})
	if !ok {
		return
	}
	required := map[string]bool{}
	if req, ok := items["required"].([]interface{}); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				required[s] = true
			}
		}
	}
	for _, k := range keys {
		key, ok := k.(string)
		if !ok || required[key] {
			continue
		}
		prop, ok := props[key].(map[string]interface{})
		if !ok {
			continue
		}
		if _, has := prop["default"]; has {
			continue
		}
		switch prop["type"] {
		case "string":
			prop["default"] = ""
		case "integer", "number":
			prop["default"] = int64(0)
		}
	}
}

// relaxCRDSchemas is used when a CRD is still rejected as invalid: the
// custom resources then load without validation instead of failing as
// "kind is not served".
func relaxCRDSchemas(obj *unstructured.Unstructured) bool {
	versions, ok, err := unstructured.NestedSlice(obj.Object, "spec", "versions")
	if err != nil || !ok {
		return false
	}
	for _, v := range versions {
		vm, ok := v.(map[string]interface{})
		if !ok {
			continue
		}
		vm["schema"] = map[string]interface{}{
			"openAPIV3Schema": map[string]interface{}{
				"type":                                 "object",
				"x-kubernetes-preserve-unknown-fields": true,
			},
		}
	}
	if err := unstructured.SetNestedSlice(obj.Object, versions, "spec", "versions"); err != nil {
		return false
	}
	ann := obj.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[SchemaRelaxedAnnotation] = "true"
	obj.SetAnnotations(ann)
	return true
}

// SchemaRelaxedAnnotation marks a CRD loaded with a permissive schema
// because the bundle's schema was rejected.
const SchemaRelaxedAnnotation = "sim.harvesterhci.io/schema-relaxed"
