package objects

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/validation"
)

// writeNodeZip writes a node zip with the given entries (name -> content).
func writeNodeZip(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0644))
}

func TestContainerNameFromLogFile(t *testing.T) {
	cases := map[string]string{
		"kubelet.log":                    "kubelet",
		"kernel.log.1":                   "kernel-1",
		"kernel-1.log":                   "kernel-1",
		"NetworkManager.log":             "networkmanager",
		"syslog.1":                       "syslog-1",
		"syslog":                         "syslog",
		"k3s-service.log":                "k3s-service",
		"rke2_server.log":                "rke2-server",
		"messages-20240101.gz":           "messages-20240101-gz",
		"...log":                         "log",
		strings.Repeat("a", 80) + ".log": strings.Repeat("a", 63),
	}
	for in, want := range cases {
		got := containerNameFromLogFile(in)
		assert.Equal(t, want, got, in)
		assert.Empty(t, validation.IsDNS1123Label(got), "%s -> %s is not a valid container name", in, got)
	}
}

func TestNodeLogContainerNamesAreUniqueAndValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node-a.zip")
	writeNodeZip(t, path, map[string]string{
		"node-a/logs/kernel.log":         "k0",
		"node-a/logs/kernel.log.1":       "k1",
		"node-a/logs/kernel-1.log":       "k1-new",
		"node-a/logs/NetworkManager.log": "nm",
		"node-a/logs/syslog.1":           "s1",
		"node-a/logs/sub/kubelet.log":    "kubelet",
		"node-a/configs/etc/logs/x.yaml": "not a log",
		"node-a/configs/os-release":      "ID=x",
		"node-a/logs/":                   "",
	})
	r, err := zip.OpenReader(path)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()

	m := NodeLogContainerNames(r.File)
	assert.Len(t, m.Names, 6, "every log file gets a container, configs never do: %v", m.Names)
	seen := map[string]bool{}
	for _, n := range m.Names {
		assert.Empty(t, validation.IsDNS1123Label(n), n)
		assert.False(t, seen[n], "duplicate %s", n)
		seen[n] = true
		assert.Contains(t, m.Files, n)
	}
	assert.Contains(t, m.Names, "kernel")
	assert.Contains(t, m.Names, "networkmanager")
	assert.Contains(t, m.Names, "syslog-1")
	assert.Contains(t, m.Names, "kubelet")

	// deterministic: a second pass yields the same mapping
	again := NodeLogContainerNames(r.File)
	assert.Equal(t, m.Names, again.Names)
	for n, f := range m.Files {
		assert.Equal(t, f.Name, again.Files[n].Name)
	}
}

func TestWalkZipFilesBuildsValidPod(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodes", "node-a.zip")
	writeNodeZip(t, path, map[string]string{
		"node-a/logs/kernel.log":                      "k0",
		"node-a/logs/kernel.log.1":                    "k1",
		"node-a/logs/NetworkManager.log":              "nm",
		"node-a/configs/etc/rancher/rke2/config.yaml": "token: \"***\"",
	})
	pod, nc, err := walkZipFiles(path)
	require.NoError(t, err)
	require.NotNil(t, pod)
	assert.Equal(t, "node-a", pod.Name)
	assert.Equal(t, "node-a", pod.Spec.NodeName)
	require.Len(t, pod.Spec.Containers, 3)
	for _, c := range pod.Spec.Containers {
		assert.Empty(t, validation.IsDNS1123Label(c.Name), c.Name)
	}
	require.Len(t, nc.Spec, 1)
	assert.Equal(t, "node-a/configs/etc/rancher/rke2/config.yaml", nc.Spec[0].FileName)
}

func TestGenerateNodeZipListIgnoresNonZipFiles(t *testing.T) {
	bundle := t.TempDir()
	writeNodeZip(t, filepath.Join(bundle, "nodes", "node-a.zip"), map[string]string{"node-a/logs/a.log": "a"})
	require.NoError(t, os.WriteFile(filepath.Join(bundle, "nodes", "notes.zip.txt"), []byte("x"), 0644))
	list, err := generateNodeZipList(bundle)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "node-a.zip", filepath.Base(list[0]))
}

func TestHasDirSegment(t *testing.T) {
	assert.True(t, hasDirSegment("node/logs/a.log", "logs"))
	assert.False(t, hasDirSegment("node/logs", "logs"), "the entry itself is not a directory segment")
	assert.False(t, hasDirSegment("node-logs/a.log", "logs"))
	assert.False(t, hasDirSegment("node/configs/mylogs.yaml", "logs"))
}
