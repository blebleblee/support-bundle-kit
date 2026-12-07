package collectors

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
	"k8s.io/client-go/rest"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
)

// multiGroupServer serves discovery for several API groups, each with one
// namespaced resource in namespace "ns", and lets a test break any of them.
type multiGroupServer struct {
	mu sync.Mutex
	// group -> number of items its list returns (paged by limit/continue)
	items map[string]int
	// discoveryFails: groups whose /apis/<g>/v1 discovery returns 503
	discoveryFails map[string]bool
	// listStatus: groups whose list returns this HTTP status
	listStatus map[string]int
	// failPage: group -> 1-based page that returns 500
	failPage map[string]int
	// hang: groups whose list never answers (until the server closes)
	hang     map[string]bool
	release  chan struct{}
	requests map[string]int
}

var resourceOf = map[string]string{"": "configmaps", "good.io": "widgets", "broken.io": "gizmos", "denied.io": "things", "slow.io": "sleepers"}

func kindOf(res string) string {
	return strings.TrimSuffix(strings.ToUpper(res[:1])+res[1:], "s")
}

func newMultiGroupServer(t *testing.T) (*multiGroupServer, *client.DiscoveryClient) {
	t.Helper()
	f := &multiGroupServer{
		items:          map[string]int{"": 2, "good.io": 2, "broken.io": 2, "denied.io": 2, "slow.io": 2},
		discoveryFails: map[string]bool{}, listStatus: map[string]int{}, failPage: map[string]int{},
		hang: map[string]bool{}, release: make(chan struct{}), requests: map[string]int{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(func() {
		close(f.release)
		srv.Close()
	})
	dc, err := client.NewDiscoveryClient(context.Background(), &rest.Config{Host: srv.URL})
	require.NoError(t, err)
	return f, dc
}

func (f *multiGroupServer) resourceList(group string) string {
	res := resourceOf[group]
	gv := "v1"
	if group != "" {
		gv = group + "/v1"
	}
	return fmt.Sprintf(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":%q,"resources":[{"name":%q,"namespaced":true,"kind":%q,"verbs":["get","list","watch"]}]}`,
		gv, res, kindOf(res))
}

func (f *multiGroupServer) handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	p := r.URL.Path
	switch {
	case p == "/api":
		_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"],"serverAddressByClientCIDRs":[{"clientCIDR":"0.0.0.0/0","serverAddress":"127.0.0.1"}]}`))
		return
	case p == "/apis":
		var groups []string
		for _, g := range []string{"good.io", "broken.io", "denied.io", "slow.io"} {
			groups = append(groups, fmt.Sprintf(`{"name":%q,"versions":[{"groupVersion":"%s/v1","version":"v1"}],"preferredVersion":{"groupVersion":"%s/v1","version":"v1"}}`, g, g, g))
		}
		_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[` + strings.Join(groups, ",") + `]}`))
		return
	case p == "/api/v1":
		_, _ = w.Write([]byte(f.resourceList("")))
		return
	case strings.HasPrefix(p, "/apis/") && strings.Count(p, "/") == 3:
		g := strings.Split(p, "/")[2]
		f.mu.Lock()
		fail := f.discoveryFails[g]
		f.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"service unavailable","reason":"ServiceUnavailable","code":503}`))
			return
		}
		_, _ = w.Write([]byte(f.resourceList(g)))
		return
	}

	// lists: /api/v1/namespaces/ns/<res> or /apis/<g>/v1/namespaces/ns/<res>
	group := ""
	if strings.HasPrefix(p, "/apis/") {
		group = strings.Split(p, "/")[2]
	}
	if !strings.HasSuffix(p, "/namespaces/ns/"+resourceOf[group]) {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	f.requests[group]++
	page := f.requests[group]
	status, hang, failPage, n := f.listStatus[group], f.hang[group], f.failPage[group], f.items[group]
	f.mu.Unlock()
	if hang {
		select {
		case <-f.release:
		case <-r.Context().Done():
		}
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"%s is forbidden: User cannot list resource","reason":"Forbidden","code":%d}`, resourceOf[group], status)
		return
	}
	if failPage != 0 && page == failPage {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"etcdserver: request timed out","reason":"InternalError","code":500}`))
		return
	}
	start := 0
	if c := r.URL.Query().Get("continue"); c != "" {
		start, _ = strconv.Atoi(c)
	}
	end := n
	meta := map[string]interface{}{"resourceVersion": "1"}
	if l, _ := strconv.Atoi(r.URL.Query().Get("limit")); l > 0 && start+l < n {
		end = start + l
		meta["continue"] = strconv.Itoa(end)
	}
	items := make([]map[string]interface{}, 0, end-start)
	for i := start; i < end; i++ {
		items = append(items, map[string]interface{}{"metadata": map[string]interface{}{"name": fmt.Sprintf("o-%05d", i), "namespace": "ns"}})
	}
	b, _ := json.Marshal(map[string]interface{}{"kind": "List", "apiVersion": "v1", "metadata": meta, "items": items})
	_, _ = w.Write(b)
}

// collectNS runs the default module for namespace "ns" and returns the
// written files (relative paths) and the error log.
func collectNS(t *testing.T, dc *client.DiscoveryClient) (map[string][]byte, string) {
	t.Helper()
	dir := t.TempDir()
	var errLog bytes.Buffer
	m := defaultModule{c: NewCommonModule(dc, nil, noExclude, dir, &errLog), name: "Default"}
	m.generateDiscoveredNamespacedYAMLs("ns", filepath.Join(dir, "namespaced", "ns"), &errLog)
	files := map[string][]byte{}
	require.NoError(t, filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(filepath.Join(dir, "namespaced", "ns"), path)
		b, err := os.ReadFile(path)
		files[filepath.ToSlash(rel)] = b
		return err
	}))
	return files, errLog.String()
}

func itemCount(t *testing.T, b []byte) int {
	t.Helper()
	var list struct {
		Items []interface{} `yaml:"items"`
	}
	require.NoError(t, yaml.Unmarshal(b, &list))
	return len(list.Items)
}

func TestHealthyClusterCollectsEveryGroup(t *testing.T) {
	_, dc := newMultiGroupServer(t)
	files, errLog := collectNS(t, dc)
	assert.Empty(t, errLog)
	for _, f := range []string{"v1/configmaps.yaml", "good.io/v1/widgets.yaml", "broken.io/v1/gizmos.yaml", "denied.io/v1/things.yaml", "slow.io/v1/sleepers.yaml"} {
		assert.Contains(t, files, f)
	}
}

func TestDiscoveryFailureOfSomeGroupsKeepsTheRest(t *testing.T) {
	f, dc := newMultiGroupServer(t)
	f.discoveryFails["broken.io"] = true
	f.discoveryFails["denied.io"] = true
	files, errLog := collectNS(t, dc)
	assert.Contains(t, files, "v1/configmaps.yaml")
	assert.Contains(t, files, "good.io/v1/widgets.yaml")
	assert.Contains(t, files, "slow.io/v1/sleepers.yaml")
	assert.NotContains(t, files, "broken.io/v1/gizmos.yaml")
	assert.Contains(t, errLog, "Partial API discovery failure")
	assert.Contains(t, errLog, "broken.io/v1")
	assert.Contains(t, errLog, "denied.io/v1")
}

func TestForbiddenResourceIsRecordedAndOthersCollected(t *testing.T) {
	f, dc := newMultiGroupServer(t)
	f.listStatus["denied.io"] = http.StatusForbidden
	f.listStatus[""] = http.StatusForbidden
	files, errLog := collectNS(t, dc)
	assert.NotContains(t, files, "denied.io/v1/things.yaml")
	assert.NotContains(t, files, "v1/configmaps.yaml")
	assert.Contains(t, files, "good.io/v1/widgets.yaml")
	assert.Contains(t, errLog, "/apis/denied.io/v1/namespaces/ns/things")
	assert.Contains(t, errLog, "/api/v1/namespaces/ns/configmaps")
	assert.Contains(t, errLog, "forbidden")
	assert.Equal(t, 1, f.requests["denied.io"], "a 403 is not retried")
}

func TestServerErrorMidListKeepsFirstPagesAndRecordsIncomplete(t *testing.T) {
	setPageSize(t, 2)
	f, dc := newMultiGroupServer(t)
	f.items["good.io"] = 7
	f.failPage["good.io"] = 3
	files, errLog := collectNS(t, dc)
	require.Contains(t, files, "good.io/v1/widgets.yaml")
	assert.Equal(t, 4, itemCount(t, files["good.io/v1/widgets.yaml"]), "pages before the failure are kept")
	assert.Contains(t, errLog, "page 3 (list is incomplete)")
	assert.Contains(t, errLog, "/apis/good.io/v1/namespaces/ns/widgets")
	assert.Contains(t, files, "slow.io/v1/sleepers.yaml", "later resources are still collected")
}

func TestVeryLargeListIsPagedAndComplete(t *testing.T) {
	setPageSize(t, 500)
	f, dc := newMultiGroupServer(t)
	f.items["good.io"] = 12345
	files, errLog := collectNS(t, dc)
	assert.Empty(t, errLog)
	assert.Equal(t, 12345, itemCount(t, files["good.io/v1/widgets.yaml"]))
	assert.Equal(t, 25, f.requests["good.io"], "ceil(12345/500) bounded requests")
}

// With a list request timeout, one list that never answers (an aggregated API
// whose backend hangs, an overloaded etcd) is recorded and the collection
// moves on instead of blocking the cluster phase.
func TestHangingListDoesNotBlockCollection(t *testing.T) {
	old := client.ListRequestTimeout
	client.ListRequestTimeout = 2 * time.Second
	t.Cleanup(func() { client.ListRequestTimeout = old })
	f, dc := newMultiGroupServer(t)
	f.hang["broken.io"] = true

	type result struct {
		files  map[string][]byte
		errLog string
	}
	done := make(chan result, 1)
	go func() {
		files, errLog := collectNS(t, dc)
		done <- result{files, errLog}
	}()
	select {
	case r := <-done:
		assert.Contains(t, r.files, "slow.io/v1/sleepers.yaml", "resources after the hanging one are collected")
		assert.Contains(t, r.errLog, "/apis/broken.io/v1/namespaces/ns/gizmos")
	case <-time.After(3 * time.Minute):
		t.Fatal("collection still blocked on one hanging list after 3 minutes")
	}
}
