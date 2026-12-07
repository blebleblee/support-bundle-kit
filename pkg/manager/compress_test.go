package manager

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Packaging deletes each source file once it is in the archive, so the
// peak disk use is about the size of the bundle, not twice that.
func TestCompressBundleRemovesSourcesAndKeepsContent(t *testing.T) {
	tempDir := t.TempDir()
	m := &SupportBundleManager{OutputDir: tempDir, bundleFileName: "sb_test_2026-12-05.zip"}
	work := m.getWorkingDir()
	files := map[string]string{
		"metadata.yaml":                 "a: b\n",
		"yamls/cluster/v1/nodes.yaml":   strings.Repeat("node\n", 1000),
		"logs/ns/pod/c.log":             "log line\n",
		"nodes/node-a.zip":              "PK-not-really-a-zip",
		"empty/dir/.keep":               "",
		"metadata/notes.txt":            "notes\n",
		"bundleGenerationError.log":     "x\n",
		"yamls/namespaced/a b/odd.yaml": "spaces\n",
	}
	for p, c := range files {
		writeFile(t, filepath.Join(work, p), c, 0644)
	}

	// observe the source tree while files are added
	var seenSourceBytes []int64
	compressHook = func() { seenSourceBytes = append(seenSourceBytes, treeSize(t, tempDir, "sb_test_2026-12-05")) }
	defer func() { compressHook = nil }()

	require.NoError(t, m.compressBundle())

	_, err := os.Stat(filepath.Join(tempDir, "sb_test_2026-12-05"))
	assert.True(t, os.IsNotExist(err), "the source tree is removed")
	require.NotEmpty(t, seenSourceBytes)
	for i := 1; i < len(seenSourceBytes); i++ {
		assert.LessOrEqual(t, seenSourceBytes[i], seenSourceBytes[i-1], "sources shrink while packaging")
	}

	zr, err := zip.OpenReader(m.getBundlefile())
	require.NoError(t, err)
	defer func() { _ = zr.Close() }()
	got := map[string]string{}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		require.NoError(t, err)
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		got[strings.TrimPrefix(f.Name, "sb_test_2026-12-05/")] = string(b)
	}
	assert.Equal(t, files, got)
	sort.Strings(names)
	assert.Contains(t, names, "sb_test_2026-12-05/", "entries keep the bundle directory prefix")

	_, err = os.Lstat(filepath.Join(tempDir, "bundle.zip"))
	assert.True(t, os.IsNotExist(err), "no bundle.zip link")
	fi, err := os.Stat(m.getBundlefile())
	require.NoError(t, err)
	assert.Equal(t, fi.Size(), m.status.FileSize)
}

func treeSize(t *testing.T, root, dir string) int64 {
	var n int64
	_ = filepath.Walk(filepath.Join(root, dir), func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n += info.Size()
		}
		return nil
	})
	return n
}
