// Package secretscan looks for well-known credential shapes in a collected
// bundle before it is packaged. It never modifies files and never records a
// matched value or any part of it: findings carry the file, line, kind and
// the length of the match.
package secretscan

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ReportName is the report written at the bundle root.
const ReportName = "secret-scan.txt"

// Kinds of findings.
const (
	KindPrivateKey     = "pem-private-key"
	KindJWT            = "jwt"
	KindGitHubToken    = "github-token"
	KindAWSAccessKey   = "aws-access-key-id"
	KindSlackToken     = "slack-token"
	KindRancherToken   = "rancher-api-token"
	KindBearer         = "authorization-bearer"
	KindKubeconfigCred = "kubeconfig-credential"
	KindAWSSecretKey   = "aws-secret-access-key"
	KindURLPassword    = "url-password"
	KindURLToken       = "url-token"
	KindKeyValue       = "credential-key-value"
)

// Options bound the scan.
type Options struct {
	// Timeout ends the scan; files not reached are counted as not scanned.
	Timeout time.Duration
	// MaxFileBytes is read at most from one file (the start of the file).
	MaxFileBytes int64
	// MaxTotalBytes ends the scan once this much was read.
	MaxTotalBytes int64
}

// DefaultOptions keep the scan to a few minutes on large bundles.
var DefaultOptions = Options{
	Timeout:       3 * time.Minute,
	MaxFileBytes:  256 << 20,
	MaxTotalBytes: 8 << 30,
}

// Finding is one credential-shaped match. The value is never stored.
type Finding struct {
	File   string
	Line   int
	Kind   string
	Length int // of the matched value
}

// Result is the outcome of a scan.
type Result struct {
	Findings     []Finding
	FilesScanned int
	BytesScanned int64
	Skipped      int // binary, compressed or unreadable files
	NotScanned   int // files left when a limit was reached
	Truncated    int // files read only up to MaxFileBytes
	// SupportconfigArchives are supportconfig archives (scc_*.txz) in the
	// bundle: compressed, so neither redacted nor scanned.
	SupportconfigArchives []string
	Duration              time.Duration
}

type rule struct {
	kind     string
	hints    [][]byte // the line must contain one of these (cheap prefilter)
	re       *regexp.Regexp
	group    int // capture group holding the credential (0: whole match)
	nodeOnly bool
	accept   func(string) bool
}

var rules = []rule{
	{kind: KindPrivateKey, hints: [][]byte{[]byte("PRIVATE KEY-----")},
		re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED )?PRIVATE KEY-----`)},
	{kind: KindGitHubToken, hints: [][]byte{[]byte("gh"), []byte("github_pat_")},
		re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{60,})\b`)},
	{kind: KindAWSAccessKey, hints: [][]byte{[]byte("AKIA"), []byte("ASIA")},
		re:     regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`),
		accept: func(v string) bool { return !strings.HasSuffix(v, "EXAMPLE") }},
	{kind: KindSlackToken, hints: [][]byte{[]byte("xox"), []byte("hooks.slack.com")},
		re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}|https://hooks\.slack\.com/services/T[A-Z0-9]+/B[A-Z0-9]+/[A-Za-z0-9]+`)},
	{kind: KindRancherToken, hints: [][]byte{[]byte("token-"), []byte("kubeconfig-u")},
		re: regexp.MustCompile(`\b(?:token-[a-z0-9]{5}|kubeconfig-u(?:ser)?-[a-z0-9]+):[a-z0-9]{50,64}\b`)},
	{kind: KindJWT, hints: [][]byte{[]byte("eyJ")},
		re:     regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`),
		accept: jwtHeaderIsJSON},
	{kind: KindBearer, hints: [][]byte{[]byte("earer")},
		re:    regexp.MustCompile(`(?i)\bauthorization["']?\s*[:=]\s*["']?bearer\s+([A-Za-z0-9._~+/=-]{20,})`),
		group: 1},
	{kind: KindAWSSecretKey, hints: [][]byte{[]byte("ecret_access_key"), []byte("ECRET_ACCESS_KEY"), []byte("ecretAccessKey")},
		re:     regexp.MustCompile(`(?i)(?:aws_secret_access_key|secretaccesskey)["']?\s*[:=]\s*["']?([A-Za-z0-9/+=]{40})(?:[^A-Za-z0-9/+=]|$)`),
		group:  1,
		accept: notPlaceholder},
	{kind: KindURLPassword, hints: [][]byte{[]byte("://")},
		re:     regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@"']+:([^/\s@"']+)@`),
		group:  1,
		accept: notPlaceholder},
	// tokens in Rancher import and Elemental registration URLs, signed URLs
	{kind: KindURLToken, hints: [][]byte{[]byte("/v3/import/")},
		re:     regexp.MustCompile(`/v3/import/([A-Za-z0-9]{20,})`),
		group:  1,
		accept: notPlaceholder},
	{kind: KindURLToken, hints: [][]byte{[]byte("/elemental/registration/")},
		re:     regexp.MustCompile(`/elemental/registration/([^/\s"'?#&*]{8,})`),
		group:  1,
		accept: notPlaceholder},
	{kind: KindURLToken, hints: [][]byte{[]byte("sig="), []byte("ignature="), []byte("Amz-"), []byte("amz-"), []byte("token=")},
		re:     regexp.MustCompile(`(?i)[?&](?:sig|signature|x-amz-signature|x-amz-credential|x-amz-security-token|token|access_token)=([^&\s"'#]{8,})`),
		group:  1,
		accept: notPlaceholder},
	{kind: KindKubeconfigCred, hints: [][]byte{[]byte("client-key-data"), []byte("token:")}, nodeOnly: true,
		re:     regexp.MustCompile(`^\s*(?:client-key-data|token):\s*["']?([A-Za-z0-9._~+/=:-]{20,})`),
		group:  1,
		accept: func(v string) bool { return !strings.Contains(v, "***") }},
	{kind: KindKeyValue, hints: [][]byte{[]byte("ass"), []byte("wd"), []byte("ecret"), []byte("oken"), []byte("TOKEN"), []byte("SECRET"), []byte("PASS"), []byte("PWD"), []byte("pi_key"), []byte("pi-key"), []byte("piKey"), []byte("PI_KEY")},
		re:     regexp.MustCompile(`(?i)(?:password|passwd|pwd|secret|token|api[_-]?key)["']?\s*[:=]\s*["']?([^\s"',;&}\])]{8,})`),
		group:  1,
		accept: credentialLike},
}

// placeholderRE matches values that are not credentials: masks, variables,
// templates and the usual example values.
var placeholderRE = regexp.MustCompile(`(?i)^(\*+|<[^>]*>|\$\{.*|\$\(.*|\$[A-Z_]+|\{\{.*|%.*%|x+|redacted|changeme|change-me|password|secret|example|null|none|true|false)$`)

func notPlaceholder(v string) bool {
	return !strings.Contains(v, "***") && !placeholderRE.MatchString(v)
}

// refLikeRE: resource names and references (my-secret, ns:name, ns/name)
// and paths; letters only words are prose.
var refLikeRE = regexp.MustCompile(`^(/.*|[a-z0-9]([-a-z0-9.]*[a-z0-9])?([:/][a-z0-9]([-a-z0-9.]*[a-z0-9])?)?|[A-Za-z]+)$`)

// credentialLike keeps key=value findings to values that look generated:
// not a placeholder, reference, path, URL or word, and with a digit or a
// symbol besides letters.
func credentialLike(v string) bool {
	if !notPlaceholder(v) || refLikeRE.MatchString(v) || strings.Contains(v, "://") {
		return false
	}
	return strings.IndexFunc(v, func(r rune) bool { return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') }) >= 0
}

// IsJWT reports whether tok (three dot-separated base64url parts) has a
// JWT header: base64url JSON with an "alg".
func IsJWT(tok string) bool { return jwtHeaderIsJSON(tok) }

// jwtHeaderIsJSON keeps only tokens whose header decodes to a JSON object
// with an "alg", which rules out random base64 that happens to start with eyJ.
func jwtHeaderIsJSON(tok string) bool {
	head := strings.SplitN(tok, ".", 2)[0]
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(head, "="))
	if err != nil {
		return false
	}
	var h map[string]interface{}
	if json.Unmarshal(b, &h) != nil {
		return false
	}
	_, ok := h["alg"]
	return ok
}

// skippedExt are archives and binaries that are not scanned as text.
var skippedExt = map[string]bool{
	".gz": true, ".xz": true, ".bz2": true, ".zst": true, ".tgz": true, ".txz": true, ".tar": true,
	".img": true, ".qcow2": true, ".iso": true, ".so": true, ".bin": true, ".png": true, ".jpg": true,
	".zip": true, ".db": true,
}

type scanner struct {
	opts     Options
	deadline time.Time
	res      Result
	seen     map[string]bool
	stopped  bool
}

// Scan walks root and every node bundle zip inside it.
func Scan(root string, opts Options) (*Result, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultOptions.Timeout
	}
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = DefaultOptions.MaxFileBytes
	}
	if opts.MaxTotalBytes <= 0 {
		opts.MaxTotalBytes = DefaultOptions.MaxTotalBytes
	}
	start := time.Now()
	s := &scanner{opts: opts, deadline: start.Add(opts.Timeout), seen: map[string]bool{}}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			s.res.Skipped++
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if rel == ReportName {
			return nil
		}
		if s.limitReached() {
			s.res.NotScanned++
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".zip") {
			s.scanZip(path, rel)
			return nil
		}
		if skippedExt[strings.ToLower(filepath.Ext(path))] {
			s.noteArchive(rel)
			s.res.Skipped++
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			s.res.Skipped++
			return nil
		}
		defer func() { _ = f.Close() }()
		s.scanReader(f, rel, strings.HasPrefix(rel, "nodes/"))
		return nil
	})
	s.res.Duration = time.Since(start)
	sort.SliceStable(s.res.Findings, func(i, j int) bool {
		a, b := s.res.Findings[i], s.res.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return &s.res, err
}

func (s *scanner) limitReached() bool {
	if s.stopped {
		return true
	}
	if time.Now().After(s.deadline) || s.res.BytesScanned >= s.opts.MaxTotalBytes {
		s.stopped = true
	}
	return s.stopped
}

// scanZip scans the text entries of a node bundle without extracting it.
func (s *scanner) scanZip(path, rel string) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		s.res.Skipped++
		return
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if s.limitReached() {
			s.res.NotScanned++
			continue
		}
		if skippedExt[strings.ToLower(filepath.Ext(f.Name))] {
			s.noteArchive(rel + "!" + f.Name)
			s.res.Skipped++
			continue
		}
		rc, err := f.Open()
		if err != nil {
			s.res.Skipped++
			continue
		}
		s.scanReader(rc, rel+"!"+f.Name, true)
		_ = rc.Close()
	}
}

const maxLine = 1 << 20

// noteArchive records supportconfig archives, which are never scanned.
func (s *scanner) noteArchive(name string) {
	base := name
	if i := strings.LastIndexAny(base, "/!"); i >= 0 {
		base = base[i+1:]
	}
	if strings.HasPrefix(base, "scc_") {
		s.res.SupportconfigArchives = append(s.res.SupportconfigArchives, name)
	}
}

func (s *scanner) scanReader(r io.Reader, name string, nodeFile bool) {
	lr := &io.LimitedReader{R: r, N: s.opts.MaxFileBytes}
	br := bufio.NewReaderSize(lr, 64*1024)
	head, _ := br.Peek(8192)
	if bytes.IndexByte(head, 0) >= 0 {
		s.res.Skipped++
		return
	}
	s.res.FilesScanned++
	lineNo := 0
	var read int64
	for {
		line, err := readLine(br)
		if len(line) > 0 || err == nil {
			lineNo++
			read += int64(len(line)) + 1
			s.scanLine(line, name, lineNo, nodeFile)
		}
		if err != nil {
			break
		}
		if lineNo%4096 == 0 && time.Now().After(s.deadline) {
			s.stopped = true
			break
		}
	}
	s.res.BytesScanned += read
	if lr.N <= 0 {
		s.res.Truncated++
	}
}

// readLine returns the next line; lines longer than maxLine are cut (the
// rest is skipped) so one huge line cannot use unbounded memory.
func readLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(buf) < maxLine {
			buf = append(buf, chunk...)
		}
		if err != nil {
			return buf, err
		}
		if !isPrefix {
			return buf, nil
		}
	}
}

func (s *scanner) scanLine(line []byte, name string, lineNo int, nodeFile bool) {
	// one finding per credential per line: rules run from the most specific
	// kind, and a value inside (or around) one already reported on the line,
	// such as a JWT in a Bearer header, is not reported again
	var reported []string
	for _, r := range rules {
		if r.nodeOnly && !nodeFile {
			continue
		}
		hit := false
		for _, h := range r.hints {
			if bytes.Contains(line, h) {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		for _, m := range r.re.FindAllSubmatch(line, -1) {
			v := string(m[r.group])
			if alreadyRedacted(v) {
				continue
			}
			if r.accept != nil && !r.accept(v) {
				continue
			}
			if overlaps(reported, v) {
				continue
			}
			reported = append(reported, v)
			s.res.Findings = append(s.res.Findings, Finding{File: name, Line: lineNo, Kind: r.kind, Length: len(v)})
		}
	}
}

// alreadyRedacted: values masked by the kit (***) or by someone else
// (<redacted>, [REDACTED], JSON-escaped \u003credacted\u003e).
func alreadyRedacted(v string) bool {
	return strings.Contains(v, "***") || strings.Contains(strings.ToLower(v), "redacted")
}

func overlaps(reported []string, v string) bool {
	for _, prev := range reported {
		if strings.Contains(v, prev) || strings.Contains(prev, v) {
			return true
		}
	}
	return false
}

// WriteReport writes ReportName into root.
func WriteReport(root string, res *Result) error {
	var b strings.Builder
	b.WriteString("# Secret scan of this bundle: credential-shaped strings that redaction did not remove.\n")
	b.WriteString("# Values are never shown, not even in part: each finding has the file, line, kind and the length of the value.\n")
	b.WriteString("# Review or remove the listed files before sharing the bundle. Nothing was modified.\n")
	fmt.Fprintf(&b, "# files scanned: %d, bytes: %d, skipped (binary/compressed): %d, cut at the per-file limit: %d, not scanned (limit reached): %d, took: %s\n",
		res.FilesScanned, res.BytesScanned, res.Skipped, res.Truncated, res.NotScanned, res.Duration.Round(time.Millisecond))
	for _, a := range res.SupportconfigArchives {
		fmt.Fprintf(&b, "# not scanned: supportconfig archive %s (compressed; neither redacted nor scanned, review it before sharing)\n", a)
	}
	fmt.Fprintf(&b, "# findings: %d\n", len(res.Findings))
	for _, f := range res.Findings {
		fmt.Fprintf(&b, "%s:%d\t%s\tlength=%d\n", f.File, f.Line, f.Kind, f.Length)
	}
	return os.WriteFile(filepath.Join(root, ReportName), []byte(b.String()), 0644)
}
