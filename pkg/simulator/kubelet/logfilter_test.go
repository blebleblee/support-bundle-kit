package kubelet

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/virtual-kubelet/virtual-kubelet/node/api"

	"github.com/rancher/support-bundle-kit/pkg/simulator/objects"
)

func filtered(t *testing.T, in string, opts api.ContainerLogOpts, now time.Time) string {
	t.Helper()
	b, err := io.ReadAll(filterLogs(strings.NewReader(in), opts, false, now))
	require.NoError(t, err)
	return string(b)
}

func TestFilterLogsContinuationLinesFollowTheirEntry(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	in := "2026-01-01T10:00:00Z old\n  old stack\n2026-01-01T11:59:00Z new\n  new stack\n"
	got := filtered(t, in, api.ContainerLogOpts{SinceSeconds: 600}, now)
	assert.Equal(t, "new\n  new stack\n", got)
}

func TestFilterLogsFollowEndsAfterStoredLog(t *testing.T) {
	got := filtered(t, "2026-01-01T10:00:00Z a\n", api.ContainerLogOpts{Follow: true, Timestamps: true}, time.Now())
	assert.Equal(t, "2026-01-01T10:00:00Z a\n", got)
}

func TestFilterLogsKeepsLinesWithoutTimestampAndLastLineWithoutNewline(t *testing.T) {
	got := filtered(t, "plain\nlast", api.ContainerLogOpts{Tail: 1}, time.Now())
	assert.Equal(t, "last", got)
	got = filtered(t, "a\nb\nc\n", api.ContainerLogOpts{LimitBytes: 3}, time.Now())
	assert.Equal(t, "a\nb", got)
}

func TestReadZipFilesPreviousIsTheFirstRotation(t *testing.T) {
	bundle := t.TempDir()
	writeZip(t, filepath.Join(bundle, "nodes", "node-a.zip"), map[string]string{
		"node-a/logs/kernel.log":   "boot 0",
		"node-a/logs/kernel.log.1": "boot -1",
	})
	r, err := readLogFiles(bundle, objects.DefaultPodNamespace, "node-a", "kernel", true)
	require.NoError(t, err)
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, "boot -1", string(b))

	_, err = readLogFiles(bundle, objects.DefaultPodNamespace, "node-a", "kernel-1", true)
	assert.Error(t, err, "no second rotation")
}
