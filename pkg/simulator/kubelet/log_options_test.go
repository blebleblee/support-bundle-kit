package kubelet

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// getContainerLogs (kubelet.go) honours kubectl logs --tail, --since,
// --since-time, --limit-bytes and --timestamps=false. The collector fetches
// logs with timestamps (client.podLogOptions Timestamps: true), so every line
// in the bundle starts with an RFC3339 timestamp, which plain `kubectl logs`
// must not show.

// The bundle stores log lines as the collector fetched them: with timestamps.
// The lines are relative to now so --since has a defined meaning.
type logLine struct {
	at   time.Time
	text string
}

func fixtureLines(now time.Time) []logLine {
	return []logLine{
		{now.Add(-3 * time.Hour), "starting"},
		{now.Add(-2 * time.Hour), "listening on :8080"},
		{now.Add(-30 * time.Minute), "reconcile ok"},
		{now.Add(-5 * time.Minute), "reconcile failed: conflict"},
		{now.Add(-1 * time.Minute), "reconcile ok again"},
	}
}

func render(lines []logLine, timestamps bool) string {
	var b strings.Builder
	for _, l := range lines {
		if timestamps {
			b.WriteString(l.at.UTC().Format(time.RFC3339Nano) + " ")
		}
		b.WriteString(l.text + "\n")
	}
	return b.String()
}

func newLogServer(t *testing.T) (string, []logLine) {
	t.Helper()
	now := time.Now()
	lines := fixtureLines(now)
	bundle := t.TempDir()
	dir := filepath.Join(bundle, "logs", "app-ns", "app-0")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.log"), []byte(render(lines, true)), 0644))
	prev := []logLine{{now.Add(-4 * time.Hour), "previous instance"}, {now.Add(-4*time.Hour + time.Second), "panic: boom"}}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.log.1"), []byte(render(prev, true)), 0644))

	k := &KubeletSimulator{ctx: context.Background(), bundlePath: bundle}
	// podRoutes, as RunFakeKubelet serves them (tailLines=0 needs the wrapper)
	srv := httptest.NewServer(k.podRoutes())
	t.Cleanup(srv.Close)
	return srv.URL + "/containerLogs/app-ns/app-0/app", lines
}

func getLogs(t *testing.T, base string, q url.Values) (int, string) {
	t.Helper()
	u := base
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	resp, err := http.Get(u)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(b)
}

// Controls: what already works.
func TestKubeletLogsWithTimestampsReturnsTheStoredLog(t *testing.T) {
	base, lines := newLogServer(t)
	code, body := getLogs(t, base, url.Values{"timestamps": {"true"}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, render(lines, true), body)
}

func TestKubeletLogsPreviousReturnsThePreviousInstance(t *testing.T) {
	base, _ := newLogServer(t)
	code, body := getLogs(t, base, url.Values{"previous": {"true"}, "timestamps": {"true"}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Contains(t, body, "panic: boom")
	assert.NotContains(t, body, "reconcile")
}

func TestKubeletLogsUnknownContainerIsAnError(t *testing.T) {
	base, _ := newLogServer(t)
	code, _ := getLogs(t, strings.TrimSuffix(base, "/app")+"/nope", nil)
	assert.NotEqual(t, http.StatusOK, code)
}

func TestKubeletLogsWithoutTimestampsStripsThem(t *testing.T) {
	base, lines := newLogServer(t)
	_, body := getLogs(t, base, nil)
	assert.Equal(t, render(lines, false), body, "kubectl logs without --timestamps")
}

func TestKubeletLogsTail(t *testing.T) {
	base, lines := newLogServer(t)
	_, body := getLogs(t, base, url.Values{"tailLines": {"2"}, "timestamps": {"true"}})
	assert.Equal(t, render(lines[3:], true), body, "kubectl logs --tail=2")

	_, body = getLogs(t, base, url.Values{"tailLines": {"0"}, "timestamps": {"true"}})
	assert.Empty(t, body, "kubectl logs --tail=0")
}

func TestKubeletLogsSinceSeconds(t *testing.T) {
	base, lines := newLogServer(t)
	_, body := getLogs(t, base, url.Values{"sinceSeconds": {fmt.Sprint(int((10 * time.Minute).Seconds()))}, "timestamps": {"true"}})
	assert.Equal(t, render(lines[3:], true), body, "kubectl logs --since=10m")
}

func TestKubeletLogsSinceTime(t *testing.T) {
	base, lines := newLogServer(t)
	since := lines[2].at.UTC().Format(time.RFC3339)
	_, body := getLogs(t, base, url.Values{"sinceTime": {since}, "timestamps": {"true"}})
	assert.Equal(t, render(lines[2:], true), body, "kubectl logs --since-time=%s", since)
}

func TestKubeletLogsLimitBytes(t *testing.T) {
	base, lines := newLogServer(t)
	_, body := getLogs(t, base, url.Values{"limitBytes": {"20"}, "timestamps": {"true"}})
	assert.Equal(t, render(lines, true)[:20], body, "kubectl logs --limit-bytes=20")
}

func TestKubeletLogsPreviousWithTailAndNoTimestamps(t *testing.T) {
	base, _ := newLogServer(t)
	_, body := getLogs(t, base, url.Values{"previous": {"true"}, "tailLines": {"1"}})
	assert.Equal(t, "panic: boom\n", body, "kubectl logs -p --tail=1")
}
