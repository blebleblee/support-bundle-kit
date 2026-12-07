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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
)

// fakeListServer serves discovery for core/v1 configmaps and a configmap list
// in namespace "ns" that honours limit/continue.
type fakeListServer struct {
	mu        sync.Mutex
	items     []map[string]interface{}
	pages     int // list requests served
	limits    []string
	expireAt  int // offset whose continue token expires (-1: never)
	expireMax int // how many times it expires
	expired   int
}

func (f *fakeListServer) handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api":
		_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"],"serverAddressByClientCIDRs":[{"clientCIDR":"0.0.0.0/0","serverAddress":"127.0.0.1"}]}`))
		return
	case "/apis":
		_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		return
	case "/api/v1":
		_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get","list","watch"]}]}`))
		return
	case "/api/v1/namespaces/ns/configmaps":
	default:
		http.NotFound(w, r)
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages++
	f.limits = append(f.limits, r.URL.Query().Get("limit"))
	start := 0
	if c := r.URL.Query().Get("continue"); c != "" {
		start, _ = strconv.Atoi(strings.TrimPrefix(c, "off-"))
		if start == f.expireAt && f.expired < f.expireMax {
			f.expired++
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"The provided continue parameter is too old","reason":"Expired","code":410}`))
			return
		}
	}
	end := len(f.items)
	meta := map[string]interface{}{"resourceVersion": "77"}
	if l, _ := strconv.Atoi(r.URL.Query().Get("limit")); l > 0 && start+l < len(f.items) {
		end = start + l
		meta["continue"] = fmt.Sprintf("off-%d", end)
		meta["remainingItemCount"] = len(f.items) - end
	}
	b, _ := json.Marshal(map[string]interface{}{
		"kind": "ConfigMapList", "apiVersion": "v1", "metadata": meta, "items": f.items[start:end],
	})
	_, _ = w.Write(b)
}

func newFakeListServer(t *testing.T, n int) (*fakeListServer, *client.DiscoveryClient) {
	t.Helper()
	f := &fakeListServer{expireAt: -1}
	for i := 0; i < n; i++ {
		f.items = append(f.items, map[string]interface{}{
			"metadata": map[string]interface{}{
				"name": fmt.Sprintf("cm-%02d", i), "namespace": "ns",
				"labels":      map[string]interface{}{"empty": "", "app": "x"},
				"annotations": map[string]interface{}{"note": "line one\nline two\n"},
			},
			"data": map[string]interface{}{"big": "123456789012345678901234567890", "list": "- a\n- b"},
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	dc, err := client.NewDiscoveryClient(context.Background(), &rest.Config{Host: srv.URL})
	require.NoError(t, err)
	return f, dc
}

func setPageSize(t *testing.T, n int64) {
	old := client.ListPageSize
	client.ListPageSize = n
	t.Cleanup(func() { client.ListPageSize = old })
}

func noExclude(schema.GroupVersion, metav1.APIResource) bool { return false }

// unpagedReference encodes the whole list in one go, the way the manager did
// before paging (toObj on the full response, then one yaml.v2 document).
func unpagedReference(t *testing.T, f *fakeListServer) []byte {
	t.Helper()
	full, err := json.Marshal(map[string]interface{}{
		"kind": "ConfigMapList", "apiVersion": "v1", "metadata": map[string]interface{}{"resourceVersion": "77"}, "items": f.items,
	})
	require.NoError(t, err)
	m := defaultModule{c: &common{}}
	obj, err := m.toObj(full, "v1", "ConfigMap")
	require.NoError(t, err)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	require.NoError(t, enc.Encode(obj))
	require.NoError(t, enc.Close())
	return buf.Bytes()
}

func runDefault(t *testing.T, dc *client.DiscoveryClient) ([]byte, string) {
	t.Helper()
	dir := t.TempDir()
	var errLog bytes.Buffer
	m := defaultModule{c: NewCommonModule(dc, nil, noExclude, dir, &errLog), name: "Default"}
	m.generateDiscoveredNamespacedYAMLs("ns", filepath.Join(dir, "namespaced", "ns"), &errLog)
	b, err := os.ReadFile(filepath.Join(dir, "namespaced", "ns", "v1", "configmaps.yaml"))
	if os.IsNotExist(err) {
		return nil, errLog.String()
	}
	require.NoError(t, err)
	return b, errLog.String()
}

func TestPagedListingMatchesUnpagedOutput(t *testing.T) {
	for _, tc := range []struct {
		size  int64
		pages int
	}{{3, 4}, {5, 2}, {10, 1}, {500, 1}, {0, 1}} {
		t.Run(fmt.Sprintf("limit-%d", tc.size), func(t *testing.T) {
			setPageSize(t, tc.size)
			f, dc := newFakeListServer(t, 10)
			got, errLog := runDefault(t, dc)
			assert.Empty(t, errLog)
			assert.Equal(t, string(unpagedReference(t, f)), string(got), "streamed output is byte-identical")
			assert.Equal(t, tc.pages, f.pages)
			for _, l := range f.limits {
				if tc.size > 0 {
					assert.Equal(t, strconv.FormatInt(tc.size, 10), l, "every request is bounded")
				} else {
					assert.Empty(t, l)
				}
			}
		})
	}
}

func TestPagedListingWithoutObjectsWritesNoFile(t *testing.T) {
	setPageSize(t, 3)
	f, dc := newFakeListServer(t, 0)
	got, errLog := runDefault(t, dc)
	assert.Nil(t, got)
	assert.Empty(t, errLog)
	assert.Equal(t, 1, f.pages)
}

func TestExpiredContinueRestartsOnce(t *testing.T) {
	setPageSize(t, 3)
	f, dc := newFakeListServer(t, 10)
	f.expireAt, f.expireMax = 6, 1
	got, errLog := runDefault(t, dc)
	assert.Empty(t, errLog)
	assert.Equal(t, string(unpagedReference(t, f)), string(got), "the restarted list replaces the partial one")
	assert.Equal(t, 3+4, f.pages, "3 pages before the expiry, then a full restart")
}

func TestExpiredContinueTwiceIsRecorded(t *testing.T) {
	setPageSize(t, 3)
	f, dc := newFakeListServer(t, 10)
	f.expireAt, f.expireMax = 3, 2
	_, errLog := runDefault(t, dc)
	assert.Contains(t, errLog, "/api/v1/namespaces/ns/configmaps")
	assert.Contains(t, errLog, "too old")
	assert.Equal(t, 2, f.expired)
}

func TestYAMLListSinkEmptyAfterFilter(t *testing.T) {
	// a module filter (e.g. Harvester secrets) can drop every item of a page
	path := filepath.Join(t.TempDir(), "x.yaml")
	s := newYAMLListSink(path)
	list := map[string]interface{}{"apiVersion": "v1", "kind": "List", "items": []interface{}(nil),
		"metadata": map[string]interface{}{"resourceVersion": "1", "continue": "abc"}}
	require.NoError(t, s.Page(list))
	require.NoError(t, s.Close())
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	delete(list["metadata"].(map[string]interface{}), "continue")
	want, err := yaml.Marshal(list)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}
