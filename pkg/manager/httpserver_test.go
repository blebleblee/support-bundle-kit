package manager

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/support-bundle-kit/pkg/types"
)

func newTestServer(t *testing.T, token string, nodes ...string) (*SupportBundleManager, *httptest.Server) {
	t.Helper()
	m := &SupportBundleManager{
		BundleName:    "run-1",
		OutputDir:     t.TempDir(),
		AccessToken:   token,
		ch:            make(chan struct{}),
		expectedNodes: map[string]string{},
	}
	for _, n := range nodes {
		m.expectedNodes[n] = n
	}
	m.status.BundleName = m.BundleName
	srv := httptest.NewServer((&HttpServer{manager: m}).router())
	t.Cleanup(srv.Close)
	return m, srv
}

func zipBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("node-a/logs/kernel.log")
	require.NoError(t, err)
	_, _ = w.Write([]byte("k"))
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func do(t *testing.T, method, url string, body []byte, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	require.NoError(t, err)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// markPackaged writes a finished bundle the way compressBundle records it.
func markPackaged(t *testing.T, m *SupportBundleManager, content string) {
	t.Helper()
	name := "bundle-run-1.zip"
	require.NoError(t, os.WriteFile(filepath.Join(m.OutputDir, name), []byte(content), 0644))
	m.bundleFileName = name
	m.status.SetFileinfo(name, int64(len(content)))
}

func TestBundleNotServedBeforePackaging(t *testing.T) {
	m, srv := newTestServer(t, "")

	// before packaging the bundle path used to be the output directory itself
	m.bundleFileName = ""
	for _, p := range []string{"/bundle"} {
		assert.Equal(t, http.StatusNotFound, do(t, "GET", srv.URL+p, nil, nil).StatusCode, p)
	}

	// file info recorded but the path is a directory: still not served
	require.NoError(t, os.MkdirAll(filepath.Join(m.OutputDir, "dir.zip"), 0755))
	m.status.SetFileinfo("dir.zip", 0)
	assert.Equal(t, http.StatusNotFound, do(t, "GET", srv.URL+"/bundle", nil, nil).StatusCode)

	markPackaged(t, m, "zip-content")
	resp := do(t, "GET", srv.URL+"/bundle", nil, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	b, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "zip-content", string(b))
}

func TestNoTokenKeepsEndpointsOpen(t *testing.T) {
	m, srv := newTestServer(t, "", "node-a")
	markPackaged(t, m, "zip")

	assert.Equal(t, http.StatusOK, do(t, "GET", srv.URL+"/bundle", nil, nil).StatusCode)
	assert.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-a", zipBytes(t), nil).StatusCode)
}

func TestAccessTokenProtectsBundleAndNodes(t *testing.T) {
	m, srv := newTestServer(t, "s3cret", "node-a")
	markPackaged(t, m, "zip")

	for _, p := range []string{"/bundle"} {
		assert.Equal(t, http.StatusUnauthorized, do(t, "GET", srv.URL+p, nil, nil).StatusCode, p)
		assert.Equal(t, http.StatusUnauthorized, do(t, "GET", srv.URL+p+"?token=wrong", nil, nil).StatusCode, p)
		assert.Equal(t, http.StatusUnauthorized, do(t, "GET", srv.URL+p, nil, map[string]string{AccessTokenHeader: "s3cre"}).StatusCode, p)
		assert.Equal(t, http.StatusOK, do(t, "GET", srv.URL+p+"?token=s3cret", nil, nil).StatusCode, p)
		assert.Equal(t, http.StatusOK, do(t, "GET", srv.URL+p, nil, map[string]string{AccessTokenHeader: "s3cret"}).StatusCode, p)
	}

	// node uploads: rejected without the token, nothing is written
	assert.Equal(t, http.StatusUnauthorized, do(t, "POST", srv.URL+"/nodes/node-a", zipBytes(t), nil).StatusCode)
	_, err := os.Stat(filepath.Join(m.getWorkingDir(), "nodes", "node-a.zip"))
	assert.True(t, os.IsNotExist(err), "an unauthenticated upload must not write a file")
	assert.Contains(t, pendingNodes(m), "node-a")

	assert.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-a", zipBytes(t), map[string]string{AccessTokenHeader: "s3cret"}).StatusCode)
	assert.NotContains(t, pendingNodes(m), "node-a")
}

// /status reveals the bundle name, phase, file name, size and finding
// count, so it needs the token when one is configured.
func TestStatusRequiresTokenAndCarriesBundleName(t *testing.T) {
	_, srv := newTestServer(t, "s3cret")
	assert.Equal(t, http.StatusUnauthorized, do(t, "GET", srv.URL+"/status", nil, nil).StatusCode)
	assert.Equal(t, http.StatusUnauthorized, do(t, "GET", srv.URL+"/status?token=wrong", nil, nil).StatusCode)
	assert.Equal(t, http.StatusOK, do(t, "GET", srv.URL+"/status?token=s3cret", nil, nil).StatusCode)
	resp := do(t, "GET", srv.URL+"/status", nil, map[string]string{AccessTokenHeader: "s3cret"})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var st types.ManagerStatus
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&st))
	assert.Equal(t, "run-1", st.BundleName)

	// without a configured token (Harvester's controller) it stays open
	_, open := newTestServer(t, "")
	assert.Equal(t, http.StatusOK, do(t, "GET", open.URL+"/status", nil, nil).StatusCode)
}

// pendingNodes copies the expected nodes under the lock: the HTTP handler
// completes nodes concurrently.
func pendingNodes(m *SupportBundleManager) map[string]string {
	m.nodesLock.Lock()
	defer m.nodesLock.Unlock()
	out := make(map[string]string, len(m.expectedNodes))
	for k, v := range m.expectedNodes {
		out[k] = v
	}
	return out
}

func TestNodeUploadValidation(t *testing.T) {
	m, srv := newTestServer(t, "", "node-a")
	m.allowedNodes = map[string]bool{"node-a": true}
	m.NodeBundleMaxBytes = 64

	resp := do(t, "POST", srv.URL+"/nodes/Bad_Name", zipBytes(t), nil)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	resp = do(t, "POST", srv.URL+"/nodes/..%2F..%2Fetc", zipBytes(t), nil)
	assert.NotEqual(t, http.StatusCreated, resp.StatusCode)
	resp = do(t, "POST", srv.URL+"/nodes/node-z", zipBytes(t), nil)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "nodes outside this collection are rejected")
	_, err := os.Stat(filepath.Join(m.getWorkingDir(), "nodes", "node-z.zip"))
	assert.True(t, os.IsNotExist(err), "a rejected upload writes nothing")

	resp = do(t, "POST", srv.URL+"/nodes/node-a", bytes.Repeat([]byte("x"), 1000), nil)
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
	_, err = os.Stat(filepath.Join(m.getWorkingDir(), "nodes", "node-a.zip"))
	assert.True(t, os.IsNotExist(err), "an oversized upload is removed")

	// 0 (the default) is no limit
	m.NodeBundleMaxBytes = 0
	assert.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-a", zipBytes(t), nil).StatusCode)
	assert.Equal(t, unlimited, m.nodeBundleMaxBytes())
	assert.Equal(t, unlimited, m.nodeUploadBudget())
}

func TestNodeUploadBudgetRejectsUploadsBeyondIt(t *testing.T) {
	m, srv := newTestServer(t, "", "node-a", "node-b")
	m.allowedNodes = map[string]bool{"node-a": true, "node-b": true}
	good := zipBytes(t)
	m.NodeUploadBudgetBytes = int64(len(good))*2 - 1

	require.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-a", good, nil).StatusCode)
	// a re-upload of the same node replaces it and fits
	require.Equal(t, http.StatusCreated, do(t, "POST", srv.URL+"/nodes/node-a", good, nil).StatusCode)
	// a second node does not
	assert.Equal(t, http.StatusInsufficientStorage, do(t, "POST", srv.URL+"/nodes/node-b", good, nil).StatusCode)
	_, err := os.Stat(nodeZipPath(m, "node-b"))
	assert.True(t, os.IsNotExist(err))

	b, err := os.ReadFile(filepath.Join(m.getWorkingDir(), "bundleGenerationError.log"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "node bundle of node-b rejected: the total node upload budget")
	assert.Len(t, m.status.NodeErrors, 1)

	entries, err := os.ReadDir(filepath.Join(m.getWorkingDir(), "nodes"))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary upload files are left")
}
