package kubelet

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/support-bundle-kit/pkg/simulator/objects"
)

func writeZip(t *testing.T, path string, entries map[string]string) {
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

func TestReadZipFilesResolvesSanitisedNames(t *testing.T) {
	bundle := t.TempDir()
	writeZip(t, filepath.Join(bundle, "nodes", "node-a.zip"), map[string]string{
		"node-a/logs/kernel.log":         "boot 0",
		"node-a/logs/kernel.log.1":       "boot -1",
		"node-a/logs/NetworkManager.log": "nm",
		"node-a/logs/kubelet.log":        "kubelet",
	})

	cases := map[string]string{
		"kernel":         "boot 0",
		"kernel-1":       "boot -1",
		"networkmanager": "nm",
		"kubelet":        "kubelet",
	}
	for container, want := range cases {
		r, err := readLogFiles(bundle, objects.DefaultPodNamespace, "node-a", container, false)
		require.NoError(t, err, container)
		b, err := io.ReadAll(r)
		require.NoError(t, err)
		assert.Equal(t, want, string(b), container)
	}

	_, err := readLogFiles(bundle, objects.DefaultPodNamespace, "node-a", "missing", false)
	assert.Error(t, err)
}
