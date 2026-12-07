package objects

import (
	"time"

	"github.com/sirupsen/logrus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// CRDEstablishTimeout bounds the wait for CRDs to be served before custom
// resources are applied.
var CRDEstablishTimeout = 60 * time.Second

var crdEstablishPollInterval = 500 * time.Millisecond

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// crdNames returns the names of the CRD objects in objs.
func crdNames(objs []runtime.Object) []string {
	var names []string
	for _, obj := range objs {
		gvk := obj.GetObjectKind().GroupVersionKind()
		if gvk.Group != crdGVR.Group || gvk.Kind != "CustomResourceDefinition" {
			continue
		}
		if m, ok := obj.(metav1.Object); ok && m.GetName() != "" {
			names = append(names, m.GetName())
			continue
		}
		if u, ok := obj.(*unstructured.Unstructured); ok && u.GetName() != "" {
			names = append(names, u.GetName())
		}
	}
	return names
}

func isEstablished(obj *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		cond, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		if cond["type"] == "Established" && cond["status"] == "True" {
			return true
		}
	}
	return false
}

// waitForCRDsEstablished polls until every applied CRD is Established or the
// timeout passes. CRDs that never become established are logged; objects of
// those kinds are recorded as failed objects later instead of aborting.
func (o *ObjectManager) waitForCRDsEstablished(crds []runtime.Object, timeout time.Duration) {
	pending := map[string]bool{}
	for _, n := range crdNames(crds) {
		pending[n] = true
	}
	if len(pending) == 0 {
		return
	}
	logrus.Infof("Waiting up to %s for %d CRDs to be established", timeout, len(pending))
	deadline := time.Now().Add(timeout)
	for {
		for name := range pending {
			obj, err := o.dc.Resource(crdGVR).Get(o.ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				// creation failed and was recorded as a failed object
				logrus.Warnf("CRD %s was not created, not waiting for it", name)
				delete(pending, name)
				continue
			}
			if err == nil && isEstablished(obj) {
				delete(pending, name)
			}
		}
		if len(pending) == 0 {
			logrus.Info("All CRDs are established")
			return
		}
		if time.Now().After(deadline) {
			for name := range pending {
				logrus.Warnf("CRD %s is not established after %s; its objects may fail to load", name, timeout)
			}
			return
		}
		select {
		case <-o.ctx.Done():
			return
		case <-time.After(crdEstablishPollInterval):
		}
	}
}
