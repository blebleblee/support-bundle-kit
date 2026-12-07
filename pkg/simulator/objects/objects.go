package objects

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	wranglerunstructured "github.com/rancher/wrangler/pkg/unstructured"
	"github.com/rancher/wrangler/pkg/yaml"
	"github.com/sirupsen/logrus"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
)

// GenerateClusterScopedRuntimeObjects will parse the yaml directory
// in the bundle directory and apply the cluster and namespaced objects
func GenerateClusterScopedRuntimeObjects(path string) (crd []runtime.Object, clusterObjs []runtime.Object, err error) {

	var crdList, noncrdList []string
	dir, err := filepath.Abs(filepath.Join(path, "yamls", "cluster"))
	if err != nil {
		return crd, clusterObjs, fmt.Errorf("error generating absolute path %v", err)
	}
	if !dirExists(dir) {
		logrus.Warnf("bundle has no cluster scoped objects (%s missing)", dir)
		return crd, clusterObjs, nil
	}

	err = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			fmt.Printf("prevent panic by handling failure accessing a path %q: %v\n", path, err)
			return err
		}

		if !info.IsDir() && strings.HasSuffix(path, ".yaml") {
			absPath, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			// classify by the path inside the bundle, never by the absolute
			// path, which may contain anything (e.g. a dir named "events")
			group := firstPathElement(dir, absPath)
			switch group {
			case "apiextensions.k8s.io":
				crdList = append(crdList, absPath)
			case "apiregistration.k8s.io":
				// we identify the group from the apiservice yaml and add it to skippedGroups to avoid applying it in the simulator. This is needed as the apiservice is not a CRD and is not available in the simulator.
				content, err := os.ReadFile(absPath)
				if err != nil {
					return fmt.Errorf("error reading file %s: %v", absPath, err)
				}
				if err := appendAPIServicesGroupToSkippedGroups(content); err != nil {
					return fmt.Errorf("error appending apiservice group to skippedGroups %v", err)
				}
			default:
				noncrdList = append(noncrdList, absPath)
			}

		}
		return nil
	})

	if err != nil {
		return crd, clusterObjs, fmt.Errorf("error during dir walk %v", err)
	}

	// generate objects //
	for _, v := range crdList {
		obj, err := GenerateObjects(v)
		if err != nil {
			return crd, clusterObjs, err
		}
		crd = append(crd, obj...)
	}

	for _, v := range noncrdList {
		obj, err := GenerateObjects(v)
		if err != nil {
			return crd, clusterObjs, err
		}
		clusterObjs = append(clusterObjs, obj...)
	}

	return crd, clusterObjs, nil
}

// GenerateNamespacedRuntimeObjects will return a map[string][]runtime.Object.
// the map key is the namespace and the list of objects associated with this namespaced.
// Two maps to split workloads into pods and nonpod types as pods may have dependency on other objects like service accounts.
func GenerateNamespacedRuntimeObjects(path string) (nonpods []runtime.Object, pods []runtime.Object, err error) {

	var podList, nonPodList, eventsList []string
	dir, err := filepath.Abs(filepath.Join(path, "yamls", "namespaced"))
	if err != nil {
		return nonpods, pods, fmt.Errorf("error generating absolute path %v", err)
	}
	if !dirExists(dir) {
		logrus.Warnf("bundle has no namespaced objects (%s missing)", dir)
		return nonpods, pods, nil
	}

	err = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			fmt.Printf("prevent panic by handling failure accessing a path %q: %v\n", path, err)
			return err
		}

		if !info.IsDir() && strings.HasSuffix(path, ".yaml") {
			absPath, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			// layout: <namespace>/<group>/<version>/<resource>.yaml or <namespace>/v1/<resource>.yaml
			rel, _ := filepath.Rel(dir, absPath)
			parts := strings.Split(filepath.ToSlash(rel), "/")
			base := filepath.Base(absPath)
			isMetrics := len(parts) > 1 && parts[1] == "metrics.k8s.io"
			if base == "pods.yaml" && !isMetrics {
				podList = append(podList, absPath)
			} else if base == "events.yaml" {
				eventsList = append(eventsList, absPath)
			} else {
				nonPodList = append(nonPodList, absPath)
			}

		}
		return nil
	})

	if err != nil {
		return nonpods, pods, fmt.Errorf("error during dir walk %v", err)
	}

	// Events are collected through both APIs; they are the same objects. Keep
	// the core v1 copy (legacy fields: count, first/last timestamps, source)
	// and only use events.k8s.io where a namespace has no core events file.
	eventsList = dedupeEventFiles(dir, eventsList)

	// append events to pods to ensure they are created once all pods have been setup
	podList = append(podList, eventsList...)

	// walk each list to get the runtime objects and populate the result
	// generate objects //
	for _, v := range podList {
		obj, err := GenerateObjects(v)
		if err != nil {
			return nonpods, pods, err
		}
		pods = append(pods, obj...)
	}

	for _, v := range nonPodList {
		obj, err := GenerateObjects(v)
		if err != nil {
			return nonpods, pods, err
		}
		nonpods = append(nonpods, obj...)
	}

	return nonpods, pods, err
}

// dedupeEventFiles drops <ns>/events.k8s.io/<version>/events.yaml when
// <ns>/v1/events.yaml exists, and orders core events first.
func dedupeEventFiles(dir string, files []string) []string {
	coreNS := map[string]bool{}
	for _, f := range files {
		rel, err := filepath.Rel(dir, f)
		if err != nil {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) == 3 && parts[1] == "v1" {
			coreNS[parts[0]] = true
		}
	}
	var core, other []string
	for _, f := range files {
		rel, err := filepath.Rel(dir, f)
		if err != nil {
			other = append(other, f)
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		switch {
		case len(parts) == 3 && parts[1] == "v1":
			core = append(core, f)
		case len(parts) == 4 && parts[1] == "events.k8s.io" && coreNS[parts[0]]:
			logrus.Debugf("skipping %s, core events of namespace %s are loaded instead", f, parts[0])
		default:
			other = append(other, f)
		}
	}
	return append(core, other...)
}

func dirExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// firstPathElement returns the first path element of path below dir.
func firstPathElement(dir, path string) string {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return ""
	}
	return strings.Split(filepath.ToSlash(rel), "/")[0]
}

func GenerateObjects(file string) (obj []runtime.Object, err error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return obj, fmt.Errorf("error reading file %s: %v", file, err)
	}

	obj, err = yaml.ToObjects(bytes.NewReader(content))
	if err != nil {
		return obj, fmt.Errorf("error generating objects from file %s: %v", file, err)
	}
	return obj, nil
}

func GenerateUnstructuredObjects(file string) (objs []*unstructured.Unstructured, err error) {
	runObjs, err := GenerateObjects(file)
	if err != nil {
		return objs, err
	}

	for _, runObj := range runObjs {
		obj, err := wranglerunstructured.ToUnstructured(runObj)
		if err != nil {
			return objs, err
		}
		objs = append(objs, obj)
	}

	return objs, err
}

func appendAPIServicesGroupToSkippedGroups(content []byte) error {
	apiServiceList := &apiregistrationv1.APIServiceList{}
	err := yaml.Unmarshal(content, apiServiceList)
	if err != nil {
		return fmt.Errorf("error unmarshalling apiservice list: %v", err)
	}
	// identify and skip external apiservices that are not available in the simulator. This is needed as the apiservice is not a CRD and is not available in the simulator.
	for _, apiService := range apiServiceList.Items {
		if apiService.Spec.Service != nil {
			logrus.Infof("appending apiservice group %s to skippedGroups", apiService.Spec.Group)
			skippedGroups[apiService.Spec.Group] = true
		}

	}
	return nil
}
