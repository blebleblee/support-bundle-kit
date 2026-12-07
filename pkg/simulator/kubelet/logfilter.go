package kubelet

import (
	"bufio"
	"bytes"
	"io"
	"time"

	"github.com/virtual-kubelet/virtual-kubelet/node/api"
)

// maxLogLine bounds one log line kept in memory.
const maxLogLine = 1 << 20

// filterLogs applies the kubelet log options to a stored log, as the real
// kubelet does: sinceSeconds/sinceTime, then tailLines, then timestamps,
// then limitBytes. Stored lines start with the RFC3339 timestamp the
// collector asked for; lines without one (continuations) follow the
// decision for the line before them. Lines are streamed, only tailLines are
// buffered.
func filterLogs(r io.Reader, opts api.ContainerLogOpts, tailZero bool, now time.Time) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(writeFilteredLogs(pw, r, opts, tailZero, now))
	}()
	return pr
}

func writeFilteredLogs(w io.Writer, r io.Reader, opts api.ContainerLogOpts, tailZero bool, now time.Time) error {
	if tailZero {
		return nil
	}
	var since time.Time
	switch {
	case opts.SinceSeconds > 0:
		since = now.Add(-time.Duration(opts.SinceSeconds) * time.Second)
	case !opts.SinceTime.IsZero():
		since = opts.SinceTime
	}

	out := &limitWriter{w: w, left: int64(opts.LimitBytes)}
	emit := func(line []byte) error {
		if !opts.Timestamps {
			if _, rest, ok := splitTimestamp(line); ok {
				line = rest
			}
		}
		_, err := out.Write(line)
		return err
	}

	var ring [][]byte
	next := 0
	br := bufio.NewReaderSize(r, 64*1024)
	keep := since.IsZero()
	for {
		line, err := readLogLine(br)
		if len(line) > 0 {
			if !since.IsZero() {
				if ts, _, ok := splitTimestamp(line); ok {
					keep = !ts.Before(since)
				}
			}
			if keep {
				if opts.Tail > 0 {
					if len(ring) < opts.Tail {
						ring = append(ring, line)
					} else {
						ring[next] = line
						next = (next + 1) % opts.Tail
					}
				} else if werr := emit(line); werr != nil {
					return ignoreLimit(werr)
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	for i := range ring {
		if err := emit(ring[(next+i)%len(ring)]); err != nil {
			return ignoreLimit(err)
		}
	}
	return nil
}

// readLogLine returns the next line including its newline; longer lines
// than maxLogLine are cut.
func readLogLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(buf) < maxLogLine {
			buf = append(buf, chunk...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return buf, err
	}
}

// splitTimestamp splits "2024-01-02T03:04:05.123Z rest" into the time and
// "rest".
func splitTimestamp(line []byte) (time.Time, []byte, bool) {
	i := bytes.IndexByte(line, ' ')
	if i < 20 || i > 40 {
		return time.Time{}, nil, false
	}
	ts, err := time.Parse(time.RFC3339Nano, string(line[:i]))
	if err != nil {
		return time.Time{}, nil, false
	}
	return ts, line[i+1:], true
}

var errLimitReached = io.ErrShortWrite

func ignoreLimit(err error) error {
	if err == errLimitReached {
		return nil
	}
	return err
}

// limitWriter writes at most left bytes (0: no limit, -1: limit reached),
// then reports errLimitReached.
type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.left == 0 {
		return l.w.Write(p)
	}
	if l.left < 0 {
		return 0, errLimitReached
	}
	if int64(len(p)) >= l.left {
		n, err := l.w.Write(p[:l.left])
		l.left = -1
		if err != nil {
			return n, err
		}
		return n, errLimitReached
	}
	n, err := l.w.Write(p)
	l.left -= int64(n)
	return n, err
}
