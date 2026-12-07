package manager

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/rancher/support-bundle-kit/pkg/utils"
)

// AccessTokenHeader carries the per-run access token. The token may also be
// passed as the "token" query parameter, which survives the Kubernetes
// service proxy used by UIs to download the bundle.
const (
	AccessTokenHeader     = "X-Support-Bundle-Token"
	AccessTokenQueryParam = "token"
)

// unlimited stands for "no upload limit" (--node-bundle-max-bytes and
// --node-upload-budget-bytes 0, the default).
const unlimited int64 = math.MaxInt64

func (m *SupportBundleManager) nodeBundleMaxBytes() int64 {
	if m.NodeBundleMaxBytes > 0 {
		return m.NodeBundleMaxBytes
	}
	return unlimited
}

// nodeUploadBudget limits the sum of all accepted node bundles, so a large
// cluster cannot fill the manager's volume.
func (m *SupportBundleManager) nodeUploadBudget() int64 {
	if m.NodeUploadBudgetBytes > 0 {
		return m.NodeUploadBudgetBytes
	}
	return unlimited
}

// uploadLimit returns how many bytes node may upload now: the per-node limit,
// or less when the rest of the total budget is smaller (budgetLimited). An
// earlier accepted upload of the same node is replaced, so its size is free.
func (m *SupportBundleManager) uploadLimit(node string) (limit int64, budgetLimited bool) {
	m.uploadLock.Lock()
	defer m.uploadLock.Unlock()
	limit = m.nodeBundleMaxBytes()
	if m.NodeUploadBudgetBytes <= 0 {
		return limit, false
	}
	rest := m.nodeUploadBudget() - m.uploadedBytes + m.uploadSizes[node]
	if rest < limit {
		return rest, true
	}
	return limit, false
}

// commitUpload books an accepted upload of size bytes against the budget,
// replacing the node's earlier upload, whose size it returns. ok is false
// when the budget would be exceeded (concurrent uploads).
func (m *SupportBundleManager) commitUpload(node string, size int64) (prev int64, ok bool) {
	m.uploadLock.Lock()
	defer m.uploadLock.Unlock()
	prev = m.uploadSizes[node]
	total := m.uploadedBytes - prev + size
	if m.NodeUploadBudgetBytes > 0 && total > m.NodeUploadBudgetBytes {
		return prev, false
	}
	if m.uploadSizes == nil {
		m.uploadSizes = map[string]int64{}
	}
	m.uploadedBytes = total
	m.uploadSizes[node] = size
	return prev, true
}

// releaseUpload undoes commitUpload when the file could not be stored.
func (m *SupportBundleManager) releaseUpload(node string, size, prev int64) {
	m.uploadLock.Lock()
	defer m.uploadLock.Unlock()
	m.uploadedBytes += prev - size
	m.uploadSizes[node] = prev
}

type HttpServer struct {
	context context.Context
	manager *SupportBundleManager
}

func (s *HttpServer) getStatus(w http.ResponseWriter, req *http.Request) {
	s.manager.status.RLock()
	defer s.manager.status.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(s.manager.status.ManagerStatus)
	if err != nil {
		utils.HttpResponseError(w, http.StatusInternalServerError, err)
		return
	}
}

// readyBundleFile returns the bundle path once packaging has finished. The
// zip is written in place, so its mere existence does not mean it is complete;
// the file info is only recorded after zip succeeded.
func (s *HttpServer) readyBundleFile() (string, bool) {
	s.manager.status.RLock()
	fileName := s.manager.status.FileName
	s.manager.status.RUnlock()
	if fileName == "" {
		return "", false
	}
	path := filepath.Join(s.manager.OutputDir, fileName)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

func (s *HttpServer) getBundle(w http.ResponseWriter, req *http.Request) {
	bundleFile, ok := s.readyBundleFile()
	if !ok {
		utils.HttpResponseError(w, http.StatusNotFound, errors.New("bundle is not ready"))
		return
	}
	f, err := os.Open(bundleFile)
	if err != nil {
		utils.HttpResponseError(w, http.StatusNotFound, fmt.Errorf("fail to open bundle file: %v", err))
		return
	}
	defer func() {
		_ = f.Close()
	}()

	fstat, err := f.Stat()
	if err != nil || !fstat.Mode().IsRegular() {
		utils.HttpResponseError(w, http.StatusNotFound, fmt.Errorf("fail to stat bundle file: %v", err))
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Length", strconv.FormatInt(fstat.Size(), 10))
	w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(bundleFile))
	if _, err := io.Copy(w, f); err != nil {
		logrus.WithError(err).Warn("bundle download interrupted")
		return
	}
}

func (s *HttpServer) createNodeBundle(w http.ResponseWriter, req *http.Request) {
	node := mux.Vars(req)["nodeName"]
	if node == "" {
		utils.HttpResponseError(w, http.StatusBadRequest, errors.New("empty node name"))
		return
	}

	if errs := validation.IsDNS1123Subdomain(node); len(errs) > 0 {
		utils.HttpResponseError(w, http.StatusBadRequest, fmt.Errorf("invalid node name: %s", strings.Join(errs, "; ")))
		return
	}
	if !s.manager.nodeAllowed(node) {
		utils.HttpResponseError(w, http.StatusForbidden, fmt.Errorf("node %s is not part of this collection", node))
		return
	}

	logrus.Debugf("Handle create node bundle for %s", node)
	nodesDir := filepath.Join(s.manager.getWorkingDir(), "nodes")
	err := os.MkdirAll(nodesDir, os.FileMode(0775))
	if err != nil {
		utils.HttpResponseError(w, http.StatusInternalServerError, fmt.Errorf("fail to create directory %s: %v", nodesDir, err))
		return
	}

	nodeBundle := filepath.Join(nodesDir, node+".zip")
	// The upload goes to a temporary file that is renamed into place only
	// after it was verified: a failed or rejected upload never leaves a
	// corrupt file, and never replaces a node bundle accepted earlier.
	f, err := os.CreateTemp(nodesDir, "."+node+".upload-*")
	if err != nil {
		utils.HttpResponseError(w, http.StatusInternalServerError, fmt.Errorf("fail to create a temporary file in %s: %v", nodesDir, err))
		return
	}
	tmp := f.Name()
	committed := false
	defer func() {
		_ = f.Close()
		if !committed {
			_ = os.Remove(tmp)
		}
	}()

	budgetErr := func() error {
		err := fmt.Errorf("node bundle of %s rejected: the total node upload budget of %d bytes is used up", node, s.manager.nodeUploadBudget())
		s.manager.recordNodeError("%v\n", err)
		return err
	}
	limit, budgetLimited := s.manager.uploadLimit(node)
	if limit <= 0 {
		utils.HttpResponseError(w, http.StatusInsufficientStorage, budgetErr())
		return
	}
	body := req.Body
	if limit < unlimited {
		body = http.MaxBytesReader(w, req.Body, limit)
	}
	size, err := io.Copy(f, body)
	if err == nil {
		err = f.Close()
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			if budgetLimited {
				utils.HttpResponseError(w, http.StatusInsufficientStorage, budgetErr())
				return
			}
			utils.HttpResponseError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("node bundle exceeds %d bytes", tooLarge.Limit))
			return
		}
		utils.HttpResponseError(w, http.StatusInternalServerError, err)
		return
	}

	if err := s.manager.verifyNodeBundle(tmp); err != nil {
		utils.HttpResponseError(w, http.StatusBadRequest, fmt.Errorf("fail to verify the node bundle of %s: %v", node, err))
		return
	}
	prev, ok := s.manager.commitUpload(node, size)
	if !ok {
		utils.HttpResponseError(w, http.StatusInsufficientStorage, budgetErr())
		return
	}
	if err := os.Rename(tmp, nodeBundle); err != nil {
		s.manager.releaseUpload(node, size, prev)
		utils.HttpResponseError(w, http.StatusInternalServerError, fmt.Errorf("fail to store the node bundle of %s: %v", node, err))
		return
	}
	committed = true
	s.manager.completeNode(node)
	utils.HttpResponseStatus(w, http.StatusCreated)
}

// requireToken protects a handler with the per-run access token. Without a
// configured token the handler is served as before (backward compatible).
func (s *HttpServer) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !validAccessToken(s.manager.AccessToken, req) {
			utils.HttpResponseError(w, http.StatusUnauthorized, errors.New("missing or invalid access token"))
			return
		}
		next(w, req)
	}
}

func validAccessToken(expected string, req *http.Request) bool {
	if expected == "" {
		return true
	}
	given := req.Header.Get(AccessTokenHeader)
	if given == "" {
		given = req.URL.Query().Get(AccessTokenQueryParam)
	}
	return subtle.ConstantTimeCompare([]byte(given), []byte(expected)) == 1
}

func (s *HttpServer) router() http.Handler {
	r := mux.NewRouter()
	r.UseEncodedPath()

	// /status needs the token too when one is configured: it reveals the
	// state of the run (bundle name, phase, file). Without a
	// token (Harvester's controller) it stays open.
	r.Path("/status").Methods("GET").HandlerFunc(s.requireToken(s.getStatus))
	r.Path("/bundle").Methods("GET").HandlerFunc(s.requireToken(s.getBundle))
	r.Path("/nodes/{nodeName}").Methods("POST").HandlerFunc(s.requireToken(s.createNodeBundle))
	return r
}

func (s *HttpServer) Run(m *SupportBundleManager) {
	defaultTimeout := 24 * time.Hour

	server := &http.Server{
		Addr:           ":" + ManagerPort,
		Handler:        s.router(),
		ReadTimeout:    defaultTimeout,
		WriteTimeout:   defaultTimeout,
		MaxHeaderBytes: 1 << 20,
	}
	_ = server.ListenAndServe()
}
