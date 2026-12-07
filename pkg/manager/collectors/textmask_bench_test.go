package collectors

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// BenchmarkCopyMaskedLog: container log throughput (timestamped lines).
func BenchmarkCopyMaskedLog(b *testing.B) {
	var sb strings.Builder
	lines := []string{
		"2026-12-05T10:00:00.123456789Z I1205 10:00:00.123456       1 reflector.go:123] Watch close - *v1.Pod total 5 items received",
		"2026-12-05T10:00:00.123456789Z time=\"2026-12-05T10:00:00Z\" level=info msg=\"Handling backend connection request [c-m-abc]\"",
		"2026-12-05T10:00:01.123456789Z E1205 10:00:01.000000 1 controller.go:88] error syncing 'cattle-system/rancher-webhook': handler failed",
		"2026-12-05T10:00:02.123456789Z {\"level\":\"info\",\"ts\":1733392800.1,\"logger\":\"controller\",\"msg\":\"Reconciling\",\"name\":\"x\"}",
	}
	for sb.Len() < 8<<20 {
		for _, l := range lines {
			sb.WriteString(l)
			sb.WriteString("\n")
		}
	}
	in := sb.String()
	b.SetBytes(int64(len(in)))
	for i := 0; i < b.N; i++ {
		_, _ = CopyMasked(io.Discard, bytes.NewReader([]byte(in)))
	}
}
