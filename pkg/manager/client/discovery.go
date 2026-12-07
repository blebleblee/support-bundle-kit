package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

const (
	discoveryBurst = 10000
	discoveryQPS   = 10000
)

type ParseResult func(b []byte, groupVersion, kind string, resources ...string) (interface{}, error)
type ExcludeFilter func(schema.GroupVersion, metav1.APIResource) bool

type DiscoveryClient struct {
	Context         context.Context
	discoveryClient *discovery.DiscoveryClient

	// fetchPreferred defaults to discoveryClient.ServerPreferredResources;
	// replaceable in tests.
	fetchPreferred func() ([]*metav1.APIResourceList, error)

	// The preferred resources are discovered once per client (one client per
	// collection run) instead of once per namespace.
	preferredMu     sync.Mutex
	preferredCached []*metav1.APIResourceList
	preferredDone   bool
}

func NewDiscoveryClient(ctx context.Context, config *rest.Config) (*DiscoveryClient, error) {
	newConfig := rest.CopyConfig(config)
	newConfig.Burst = discoveryBurst
	newConfig.QPS = discoveryQPS

	discoveryClient, err := discovery.NewDiscoveryClientForConfig(newConfig)
	if err != nil {
		return nil, err
	}

	return &DiscoveryClient{
		Context:         ctx,
		discoveryClient: discoveryClient,
		fetchPreferred:  discoveryClient.ServerPreferredResources,
	}, nil
}

// preferredResources returns the server's preferred resources. A partial
// discovery failure (e.g. an unavailable aggregated APIService such as
// metrics-server) is logged and tolerated, so the remaining groups are still
// collected. This matters most on the broken clusters bundles are taken from.
//
// The result is computed once and reused for the client's lifetime, and only
// listable resources are kept: create-only APIs such as tokenreviews,
// subjectaccessreviews or bindings cannot be collected and only produced
// errors. A hard failure is not cached so a later call can retry.
func (dc *DiscoveryClient) preferredResources(errLog io.Writer) ([]*metav1.APIResourceList, error) {
	dc.preferredMu.Lock()
	defer dc.preferredMu.Unlock()
	if dc.preferredDone {
		return dc.preferredCached, nil
	}
	fetch := dc.fetchPreferred
	if fetch == nil {
		fetch = dc.discoveryClient.ServerPreferredResources
	}
	lists, err := tolerateGroupDiscoveryFailure(fetch())(errLog)
	if err != nil {
		return nil, err
	}
	dc.preferredCached = listableResources(lists)
	dc.preferredDone = true
	return dc.preferredCached, nil
}

// listableResources returns copies of the lists holding only resources that
// support the list verb.
func listableResources(lists []*metav1.APIResourceList) []*metav1.APIResourceList {
	out := make([]*metav1.APIResourceList, 0, len(lists))
	for _, l := range lists {
		if l == nil {
			continue
		}
		filtered := &metav1.APIResourceList{TypeMeta: l.TypeMeta, GroupVersion: l.GroupVersion}
		for _, r := range l.APIResources {
			if hasVerb(r.Verbs, "list") {
				filtered.APIResources = append(filtered.APIResources, r)
			}
		}
		out = append(out, filtered)
	}
	return out
}

func hasVerb(verbs metav1.Verbs, verb string) bool {
	for _, v := range verbs {
		if v == verb {
			return true
		}
	}
	return false
}

func tolerateGroupDiscoveryFailure(lists []*metav1.APIResourceList, err error) func(io.Writer) ([]*metav1.APIResourceList, error) {
	return func(errLog io.Writer) ([]*metav1.APIResourceList, error) {
		if err == nil {
			return lists, nil
		}
		if discovery.IsGroupDiscoveryFailedError(err) {
			logrus.WithError(err).Warn("Partial API discovery failure, continuing with the available groups")
			if errLog != nil {
				_, _ = fmt.Fprintf(errLog, "Partial API discovery failure, continuing with the available groups: %v\n", err)
			}
			return lists, nil
		}
		return nil, err
	}
}

// ListPageSize is the number of objects requested per list call. Lists are
// read page by page (limit/continue) and every page is handed to the sink
// before the next is fetched, so memory is bounded by a page, not by the
// largest resource type in the cluster. 0 lists without a limit.
var ListPageSize int64 = 500

// ListRequestTimeout bounds one list request (one page); ListResourceBudget
// bounds all pages of one resource. With a limit, a list that hangs (an
// aggregated API whose backend does not answer, an overloaded etcd) is
// recorded as incomplete in the error log and collection moves on. 0 (the
// default) is no limit; the manager sets them from --list-request-timeout
// and --list-resource-timeout.
var (
	ListRequestTimeout time.Duration
	ListResourceBudget time.Duration
)

// ResourceSink receives the parsed pages of one resource list, in order.
type ResourceSink interface {
	// Page receives the result of ParseResult for one page (may be nil when
	// the page has no items).
	Page(obj interface{}) error
	// Reset discards everything received so far: the list is restarted.
	Reset() error
	// Close finishes the resource.
	Close() error
}

// SinkFactory returns the sink for a resource key ("<groupVersion>/<resource>").
type SinkFactory func(key string) ResourceSink

type listMeta struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
}

// listResource streams all pages of url into sink. An expired continue token
// (410) restarts the list once; a second expiry or any other error after the
// first page keeps what was written and is recorded in errLog.
func (dc *DiscoveryClient) listResource(url, groupVersion, kind string, resources []string, toObj ParseResult, sink ResourceSink, errLog io.Writer) {
	defer func() {
		if err := sink.Close(); err != nil {
			_, _ = fmt.Fprintf(errLog, "Failed to write %s: %v\n", url, err)
		}
	}()
	ctx := dc.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if ListResourceBudget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ListResourceBudget)
		defer cancel()
	}
	for attempt := 0; attempt < 2; attempt++ {
		expired, err := dc.listPages(ctx, url, groupVersion, kind, resources, toObj, sink)
		if err == nil {
			return
		}
		if expired && attempt == 0 {
			logrus.Infof("List of %s expired while paging, restarting it", url)
			if rerr := sink.Reset(); rerr != nil {
				_, _ = fmt.Fprintf(errLog, "Failed to restart %s: %v\n", url, rerr)
				return
			}
			continue
		}
		logrus.Tracef("Failed to get %s: %v", url, err)
		_, _ = fmt.Fprintf(errLog, "Failed to get %s: %v\n", url, err)
		return
	}
}

// listPages reads url page by page into sink. It reports whether the failure
// was an expired continue token.
func (dc *DiscoveryClient) listPages(ctx context.Context, url, groupVersion, kind string, resources []string, toObj ParseResult, sink ResourceSink) (bool, error) {
	cont := ""
	for page := 0; ; page++ {
		req := dc.discoveryClient.RESTClient().Get().AbsPath(url)
		if ListPageSize > 0 {
			req = req.Param("limit", strconv.FormatInt(ListPageSize, 10))
		}
		if cont != "" {
			req = req.Param("continue", cont)
		}
		result := doWithTimeout(ctx, req)
		if err := result.Error(); err != nil {
			if ctx.Err() != nil {
				err = fmt.Errorf("list did not finish within %s (list is incomplete): %w", ListResourceBudget, err)
			} else if errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("request timed out after %s (list is incomplete): %w", ListRequestTimeout, err)
			}
			expired := page > 0 && (apierrors.IsResourceExpired(err) || apierrors.IsGone(err))
			if page > 0 && !expired {
				err = fmt.Errorf("page %d (list is incomplete): %w", page+1, err)
			}
			return expired, err
		}
		b, err := result.Raw()
		if err != nil {
			return false, err
		}
		var meta listMeta
		if err := json.Unmarshal(b, &meta); err != nil {
			return false, fmt.Errorf("parse list metadata: %w", err)
		}
		obj, err := toObj(b, groupVersion, kind, resources...)
		if err != nil {
			return false, fmt.Errorf("parse objects: %w", err)
		}
		if err := sink.Page(obj); err != nil {
			return false, err
		}
		cont = meta.Metadata.Continue
		if cont == "" || ListPageSize <= 0 {
			return false, nil
		}
	}
}

// doWithTimeout runs req bounded by ListRequestTimeout; the body is read
// before the timeout's context is released.
func doWithTimeout(ctx context.Context, req *rest.Request) rest.Result {
	if ListRequestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ListRequestTimeout)
		defer cancel()
	}
	return req.Do(ctx)
}

func resourceURL(gv schema.GroupVersion, namespace, resource string) string {
	prefix := "apis"
	if gv.String() == "v1" {
		prefix = "api"
	}
	if namespace == "" {
		return fmt.Sprintf("/%s/%s/%s", prefix, gv.String(), resource)
	}
	return fmt.Sprintf("/%s/%s/namespaces/%s/%s", prefix, gv.String(), namespace, resource)
}

// collect lists every discovered resource accepted by keep into its sink.
func (dc *DiscoveryClient) collect(namespace string, keep func(schema.GroupVersion, metav1.APIResource) bool, passResource bool, toObj ParseResult, sinkFor SinkFactory, errLog io.Writer) error {
	lists, err := dc.preferredResources(errLog)
	if err != nil {
		return err
	}
	for _, list := range lists {
		if len(list.APIResources) == 0 {
			continue
		}
		gv, err := schema.ParseGroupVersion(list.GroupVersion)
		if err != nil {
			continue
		}
		for _, resource := range list.APIResources {
			if resource.Namespaced != (namespace != "") || !keep(gv, resource) {
				continue
			}
			var resources []string
			if passResource {
				resources = []string{resource.Name}
			}
			dc.listResource(resourceURL(gv, namespace, resource.Name), gv.String(), resource.Kind, resources, toObj,
				sinkFor(gv.String()+"/"+resource.Name), errLog)
		}
	}
	return nil
}

// SpecificResourcesForNamespace lists only the named resources of a namespace;
// toObj also receives the resource name for module specific filtering.
func (dc *DiscoveryClient) SpecificResourcesForNamespace(toObj ParseResult, moduleName, namespace string, targetResource []string, sinkFor SinkFactory, errLog io.Writer) error {
	wanted := make(map[string]bool)
	for _, r := range targetResource {
		wanted[r] = true
	}
	return dc.collect(namespace, func(_ schema.GroupVersion, r metav1.APIResource) bool {
		return wanted[r.Name]
	}, true, toObj, sinkFor, errLog)
}

// ResourcesForNamespace lists every namespaced resource that is not excluded.
func (dc *DiscoveryClient) ResourcesForNamespace(toObj ParseResult, namespace string, exclude ExcludeFilter, sinkFor SinkFactory, errLog io.Writer) error {
	return dc.collect(namespace, func(gv schema.GroupVersion, r metav1.APIResource) bool {
		return !exclude(gv, r)
	}, false, toObj, sinkFor, errLog)
}

// ResourcesForCluster lists every cluster scoped resource that is not excluded.
func (dc *DiscoveryClient) ResourcesForCluster(toObj ParseResult, exclude ExcludeFilter, sinkFor SinkFactory, errLog io.Writer) error {
	return dc.collect("", func(gv schema.GroupVersion, r metav1.APIResource) bool {
		return !exclude(gv, r)
	}, false, toObj, sinkFor, errLog)
}
