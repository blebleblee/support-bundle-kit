package manager

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/rancher/support-bundle-kit/pkg/types"
)

func TestParseToleration(t *testing.T) {
	type testCase struct {
		input string

		expectedToleration *corev1.Toleration
		expectError        bool
	}
	testCases := map[string]testCase{
		"valid key:NoSchedule": {
			input: "key:NoSchedule",
			expectedToleration: &corev1.Toleration{
				Key:      "key",
				Value:    "",
				Operator: corev1.TolerationOpExists,
				Effect:   corev1.TaintEffectNoSchedule,
			},
			expectError: false,
		},
		"valid key=value:NoExecute": {
			input: "key=value:NoExecute",
			expectedToleration: &corev1.Toleration{
				Key:      "key",
				Value:    "value",
				Operator: corev1.TolerationOpEqual,
				Effect:   corev1.TaintEffectNoExecute,
			},
			expectError: false,
		},
		"valid key=value:PreferNoSchedule": {
			input: "key=value:PreferNoSchedule",
			expectedToleration: &corev1.Toleration{
				Key:      "key",
				Value:    "value",
				Operator: corev1.TolerationOpEqual,
				Effect:   corev1.TaintEffectPreferNoSchedule,
			},
			expectError: false,
		},
		"invalid key:InvalidEffect": {
			input:              "key:InvalidEffect",
			expectedToleration: nil,
			expectError:        true,
		},
		"invalid key=value=NoSchedule": {
			input:              "key=value=NoSchedule",
			expectedToleration: nil,
			expectError:        true,
		},
	}

	for name, test := range testCases {
		fmt.Printf("testing %v\n", name)

		toleration, err := parseToleration(test.input)
		if !reflect.DeepEqual(toleration, test.expectedToleration) {
			t.Errorf("unexpected toleration:\nGot: %v\nWant: %v", toleration, test.expectedToleration)
		}

		if test.expectError && err == nil {
			t.Errorf("unexpected error: %v", err)
		}
	}
}

func TestRunAllPhases(t *testing.T) {
	tests := []struct {
		name             string
		requiredPhases   []RunPhase
		optionalPhases   []RunPhase
		postPhases       []RunPhase
		expectedError    bool
		expectedProgress int
	}{
		{
			name: "All pass",
			requiredPhases: []RunPhase{
				{Name: types.ManagerPhaseInit, Run: func() error { return nil }},
				{Name: types.ManagerPhaseClusterBundle, Run: func() error { return nil }},
			},
			optionalPhases: []RunPhase{
				{Name: types.ManagerPhasePrometheusBundle, Run: func() error { return nil }},
			},
			postPhases: []RunPhase{
				{Name: types.ManagerPhasePackaging, Run: func() error { return nil }},
				{Name: types.ManagerPhaseDone, Run: func() error { return nil }},
			},
			expectedError:    false,
			expectedProgress: 100,
		},
		{
			name: "First Required phase error",
			requiredPhases: []RunPhase{
				{Name: types.ManagerPhaseInit, Run: func() error { return errors.New("required phase error") }},
				{Name: types.ManagerPhaseClusterBundle, Run: func() error { return nil }},
			},
			optionalPhases: []RunPhase{
				{Name: types.ManagerPhasePrometheusBundle, Run: func() error { return nil }},
			},
			postPhases: []RunPhase{
				{Name: types.ManagerPhasePackaging, Run: func() error { return nil }},
				{Name: types.ManagerPhaseDone, Run: func() error { return nil }},
			},
			expectedError:    true,
			expectedProgress: 0,
		},
		{
			name: "Second Required phase error",
			requiredPhases: []RunPhase{
				{Name: types.ManagerPhaseInit, Run: func() error { return nil }},
				{Name: types.ManagerPhaseClusterBundle, Run: func() error { return errors.New("required phase error") }},
			},
			optionalPhases: []RunPhase{
				{Name: types.ManagerPhasePrometheusBundle, Run: func() error { return nil }},
			},
			postPhases: []RunPhase{
				{Name: types.ManagerPhasePackaging, Run: func() error { return nil }},
				{Name: types.ManagerPhaseDone, Run: func() error { return nil }},
			},
			expectedError:    true,
			expectedProgress: 20,
		},
		{
			name: "Optional phase error",
			requiredPhases: []RunPhase{
				{Name: types.ManagerPhaseInit, Run: func() error { return nil }},
				{Name: types.ManagerPhaseClusterBundle, Run: func() error { return nil }},
			},
			optionalPhases: []RunPhase{
				{Name: types.ManagerPhasePrometheusBundle, Run: func() error { return errors.New("optional phase error") }},
			},
			postPhases: []RunPhase{
				{Name: types.ManagerPhasePackaging, Run: func() error { return nil }},
				{Name: types.ManagerPhaseDone, Run: func() error { return nil }},
			},
			expectedError:    false,
			expectedProgress: 100,
		},
		{
			name: "Final Post phase error",
			requiredPhases: []RunPhase{
				{Name: types.ManagerPhaseInit, Run: func() error { return nil }},
				{Name: types.ManagerPhaseClusterBundle, Run: func() error { return nil }},
			},
			optionalPhases: []RunPhase{
				{Name: types.ManagerPhasePrometheusBundle, Run: func() error { return nil }},
			},
			postPhases: []RunPhase{
				{Name: types.ManagerPhasePackaging, Run: func() error { return nil }},
				{Name: types.ManagerPhaseDone, Run: func() error { return errors.New("post phase error") }},
			},
			expectedError:    true,
			expectedProgress: 80,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &SupportBundleManager{
				status: ManagerStatus{},
			}
			m.runAllPhases(tt.requiredPhases, tt.optionalPhases, tt.postPhases)
			assert.Equal(t, tt.expectedError, m.status.Error, "expected error %v, got %v")
			assert.Equal(t, tt.expectedProgress, m.status.Progress, "expected progress %v, got %v")
		})
	}
}

func TestCompressBundle(t *testing.T) {
	tempDir := t.TempDir()
	bundleFileName := "supportbundle_test_2026-12-01.zip"

	m := &SupportBundleManager{
		OutputDir:      tempDir,
		bundleFileName: bundleFileName,
	}

	// Create working dir
	workingDir := m.getWorkingDir()
	require.NoError(t, os.MkdirAll(workingDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "sample.txt"), []byte("sample bundle file"), 0644))

	err := m.compressBundle()
	require.NoError(t, err)

	// Verify the original bundle file exists
	assert.FileExists(t, m.getBundlefile())

}

func TestHttpServerBundleEndpoints(t *testing.T) {
	tempDir := t.TempDir()
	bundleFileName := "supportbundle_test.zip"
	bundleFilePath := filepath.Join(tempDir, bundleFileName)
	require.NoError(t, os.WriteFile(bundleFilePath, []byte("fake-zip-content"), 0644))

	m := &SupportBundleManager{
		OutputDir:      tempDir,
		bundleFileName: bundleFileName,
	}
	// served only once packaging recorded the file (see compressBundle)
	m.status.SetFileinfo(bundleFileName, int64(len("fake-zip-content")))

	r := mux.NewRouter()
	s := &HttpServer{
		manager: m,
	}
	r.Path("/bundle").Methods("GET").HandlerFunc(s.getBundle)

	// Test /bundle
	req := httptest.NewRequest("GET", "/bundle", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/zip", w.Header().Get("Content-Type"))
	assert.Equal(t, "fake-zip-content", w.Body.String())
}

func TestParseTolerationEmptyKeyToleratesEverything(t *testing.T) {
	m := &SupportBundleManager{TaintToleration: ":NoSchedule, :NoExecute"}
	tolerations := m.getTaintToleration()
	require.Len(t, tolerations, 2)
	for _, tol := range tolerations {
		assert.Equal(t, "", tol.Key)
		assert.Equal(t, corev1.TolerationOpExists, tol.Operator)
	}
	assert.Equal(t, corev1.TaintEffectNoSchedule, tolerations[0].Effect)
	assert.Equal(t, corev1.TaintEffectNoExecute, tolerations[1].Effect)

	all, err := parseToleration(":")
	require.NoError(t, err)
	assert.Equal(t, corev1.TolerationOpExists, all.Operator)
	assert.Equal(t, corev1.TaintEffect(""), all.Effect, "empty effect tolerates every effect")
}
