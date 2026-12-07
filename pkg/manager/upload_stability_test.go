package manager

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
)

func nodeZipPath(m *SupportBundleManager, node string) string {
	return filepath.Join(m.getWorkingDir(), "nodes", node+".zip")
}

// Every protected endpoint rejects a wrong token, in the header, in the
// query, and with both; nothing is written or completed.
func TestWrongTokenOnEveryEndpoint(t *testing.T) {
	m, srv := newTestServer(t, "right-token", "node-a")
	m.allowedNodes = map[string]bool{"node-a": true}
	markPackaged(t, m, "zip")

	type req struct{ method, path string }
	for _, r := range []req{{"GET", "/bundle"}, {"POST", "/nodes/node-a"}} {
		for name, try := range map[string]struct {
			query  string
			header map[string]string
		}{
			"none":                      {"", nil},
			"empty header":              {"", map[string]string{AccessTokenHeader: ""}},
			"wrong header":              {"", map[string]string{AccessTokenHeader: "wrong-token"}},
			"prefix header":             {"", map[string]string{AccessTokenHeader: "right-toke"}},
			"longer header":             {"", map[string]string{AccessTokenHeader: "right-token2"}},
			"wrong query":               {"?token=wrong-token", nil},
			"empty query":               {"?token=", nil},
			"wrong header, right query": {"?token=right-token", map[string]string{AccessTokenHeader: "wrong-token"}},
			"case changed":              {"", map[string]string{AccessTokenHeader: "RIGHT-TOKEN"}},
		} {
			resp := do(t, r.method, srv.URL+r.path+try.query, zipBytes(t), try.header)
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s %s with %s", r.method, r.path, name)
		}
	}
	_, err := os.Stat(nodeZipPath(m, "node-a"))
	assert.True(t, os.IsNotExist(err))
	assert.Contains(t, pendingNodes(m), "node-a", "no rejected request completes a node")

	// other methods on the node endpoint are not served
	code := do(t, "GET", srv.URL+"/nodes/node-a", nil, map[string]string{AccessTokenHeader: "right-token"}).StatusCode
	assert.True(t, code == http.StatusMethodNotAllowed || code == http.StatusNotFound, "GET /nodes: %d", code)
}

// A second upload from the same node replaces the first and does not
// break the completion bookkeeping.
func TestDuplicateUploadIsIdempotent(t *testing.T) {
	m, srv := newTestServer(t, "", "node-a", "node-b")
	m.allowedNodes = map[string]bool{"node-a": true, "node-b": true}
	for i := 0; i < 3; i++ {
		assert.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-a", zipBytes(t), nil).StatusCode)
	}
	assert.NotContains(t, pendingNodes(m), "node-a")
	assert.Contains(t, pendingNodes(m), "node-b", "duplicates do not complete other nodes")
	select {
	case <-m.ch:
		t.Fatal("collection reported complete while node-b is pending")
	default:
	}
	assert.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-b", zipBytes(t), nil).StatusCode)
	select {
	case <-m.ch:
	case <-time.After(time.Second):
		t.Fatal("all nodes uploaded but the collection is not complete")
	}
	// late duplicates after completion must not panic (double close)
	assert.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-b", zipBytes(t), nil).StatusCode)
}

func TestConcurrentUploadsFromAllNodesComplete(t *testing.T) {
	nodes := []string{"n-0", "n-1", "n-2", "n-3", "n-4", "n-5", "n-6", "n-7"}
	m, srv := newTestServer(t, "", nodes...)
	m.allowedNodes = map[string]bool{}
	for _, n := range nodes {
		m.allowedNodes[n] = true
	}
	var wg sync.WaitGroup
	codes := make(chan int, len(nodes)*2)
	for _, n := range nodes {
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(n string) {
				defer wg.Done()
				req, _ := http.NewRequest("POST", srv.URL+"/nodes/"+n, bytes.NewReader(zipBytes(t)))
				resp, err := http.DefaultClient.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					codes <- resp.StatusCode
				}
			}(n)
		}
	}
	wg.Wait()
	close(codes)
	created := 0
	for c := range codes {
		if c == http.StatusCreated {
			created++
		}
	}
	assert.GreaterOrEqual(t, created, len(nodes))
	select {
	case <-m.ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("not complete, pending %v", pendingNodes(m))
	}
}

// An upload over the cap is rejected with 413 and leaves no file; the node
// stays pending so the timeout records it.
func TestOversizedUploadKeepsNodePending(t *testing.T) {
	m, srv := newTestServer(t, "", "node-a")
	m.allowedNodes = map[string]bool{"node-a": true}
	m.NodeBundleMaxBytes = 128
	resp := do(t, "POST", srv.URL+"/nodes/node-a", bytes.Repeat([]byte("z"), 4096), nil)
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
	assert.Contains(t, pendingNodes(m), "node-a")
	_, err := os.Stat(nodeZipPath(m, "node-a"))
	assert.True(t, os.IsNotExist(err))
}

// createNodeBundle verifies an upload before it replaces nodes/<node>.zip:
//   - a first upload that is not a zip leaves no corrupt nodes/<node>.zip in
//     the bundle;
//   - a later bad or oversized upload keeps a node bundle that was already
//     accepted.
func TestInvalidUploadLeavesNoCorruptFile(t *testing.T) {
	m, srv := newTestServer(t, "", "node-a")
	m.allowedNodes = map[string]bool{"node-a": true}
	resp := do(t, "POST", srv.URL+"/nodes/node-a", []byte("this is not a zip"), nil)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	_, err := os.Stat(nodeZipPath(m, "node-a"))
	assert.True(t, os.IsNotExist(err), "a rejected upload must not stay in the bundle")
}

func TestBadReuploadKeepsTheAcceptedNodeBundle(t *testing.T) {
	m, srv := newTestServer(t, "", "node-a")
	m.allowedNodes = map[string]bool{"node-a": true}
	good := zipBytes(t)
	require.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-a", good, nil).StatusCode)

	assert.Equal(t, http.StatusBadRequest, do(t, "POST", srv.URL+"/nodes/node-a", []byte("garbage"), nil).StatusCode)
	b, err := os.ReadFile(nodeZipPath(m, "node-a"))
	require.NoError(t, err, "the accepted bundle must survive a bad re-upload")
	assert.Equal(t, good, b)

	m.NodeBundleMaxBytes = 16
	assert.Equal(t, http.StatusRequestEntityTooLarge, do(t, "POST", srv.URL+"/nodes/node-a", bytes.Repeat([]byte("z"), 64), nil).StatusCode)
	b, err = os.ReadFile(nodeZipPath(m, "node-a"))
	require.NoError(t, err, "the accepted bundle must survive an oversized re-upload")
	assert.Equal(t, good, b)
}

// A node whose agent never uploads: the wait ends at the node timeout, the
// node is recorded, and nodes that did upload are not.
func TestSilentAgentTimesOutAndOnlyItIsRecorded(t *testing.T) {
	m, srv := newTestServer(t, "", "quiet-node", "busy-node")
	m.allowedNodes = map[string]bool{"quiet-node": true, "busy-node": true}
	m.NodeTimeout = 300 * time.Millisecond
	require.NoError(t, os.MkdirAll(m.getWorkingDir(), 0755))
	require.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/busy-node", zipBytes(t), nil).StatusCode)

	start := time.Now()
	m.waitNodesCompleted()
	assert.Less(t, time.Since(start), 5*time.Second)
	b, err := os.ReadFile(filepath.Join(m.getWorkingDir(), "bundleGenerationError.log"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "Collection timed out for node: quiet-node")
	assert.NotContains(t, string(b), "busy-node")
}

// Agent pods of other runs are ignored; unscheduled pods name their node.
func TestSplitAgentPodsIgnoresOtherRunsAndNamesUnscheduled(t *testing.T) {
	owned := func(name, node, target string) corev1.Pod {
		return agentPod(name, "supportbundle-agent-run-1", node, target)
	}
	pods := []corev1.Pod{
		owned("a", "node-a", ""),
		owned("b", "", "node-b"),
		agentPod("x", "supportbundle-agent-other", "node-x", ""),
		owned("c", "", ""),
	}
	scheduled, unscheduled := splitAgentPods(pods, "supportbundle-agent-run-1")
	require.Len(t, scheduled, 1)
	assert.Equal(t, "node-a", scheduled[0].Spec.NodeName)
	assert.Equal(t, []string{"node-b", "pod c"}, unscheduled)
}
