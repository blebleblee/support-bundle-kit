package collectors

import (
	"bufio"
	"bytes"
	"io"
	"regexp"
	"strings"

	"github.com/rancher/support-bundle-kit/pkg/manager/secretscan"
)

// Line masking for free text: shell commands in container args, multi-line
// string values (ConfigMap data, embedded application config) and container
// logs. It masks
//   - private keys (PEM blocks, on one line, JSON-escaped or across lines),
//   - values of credential-named keys in key=value, key: value, "key":"value"
//     and env-style KEY=value forms (AWS_SECRET_ACCESS_KEY=x, password=x),
//     quoted values up to the closing quote; a pair nested in the value of
//     another key (--from-literal=password=x, JAVA_OPTS=-Dx.password=y) is
//     found too, because only the key and separator are matched and the
//     value is scanned again when the key is not sensitive,
//   - --flag=value / --flag value for credential-named flags,
//   - URL credentials (scheme://user:pass@, scheme://:pass@), tokens in
//     Rancher import and Elemental registration URLs, and signed URL query
//     parameters (sig, X-Amz-Signature, access_token, ...),
//   - Authorization: Bearer|Basic values,
//   - curl -u user:pass, mysql -pPASS, sshpass -p PASS and chpasswd lists,
//   - Rancher API/kubeconfig tokens, JWTs and AWS access key IDs anywhere.
//
// Keys are classified like object keys (keyClass), so secretName,
// passwordPolicy or tokenTTL are not masked, and values that are absolute
// paths, references, placeholders or already masked are kept. In prose
// ("failed to refresh token: Unauthorized") a key: value whose value is a
// common error word is kept.

var (
	// key and separator; the value is parsed by valueSpan
	kvKeyRE = regexp.MustCompile(`(?:^|[\s{,;(&?"'\[=:-])(?:\\?["'])?([A-Za-z_][A-Za-z0-9_.-]*)(?:\\?["'])?(\s*[:=]\s*)`)
	// --flag=value or --flag value (the value of the next word)
	flagKeyRE = regexp.MustCompile(`(?:^|\s)--?([A-Za-z0-9_.-]+)(=|[ \t]+)`)
	authzRE   = regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)([A-Za-z0-9._~+/=-]{8,})`)
	letterRE  = regexp.MustCompile(`^[A-Za-z]+$`)

	pemInlineRE = regexp.MustCompile(`(-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----)(.*?)(-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	pemBeginRE  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----\s*$`)
	pemEndRE    = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	pemBodyRE   = regexp.MustCompile(`^(\s*)(?:[A-Za-z0-9+/=]+|(?:Proc-Type|DEK-Info):.*)\s*$`)
	// logPrefixRE: the timestamp the API server puts before container log
	// lines (Timestamps: true), with the CRI stream and tag of a raw CRI log
	// ("stdout F "), or a syslog/journal prefix of node logs; then an
	// optional klog header ("I1205 10:00:00.000000  1 x.go:1] ")
	logPrefixRE = regexp.MustCompile(`^(?:\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\s+(?:(?:stdout|stderr) [FP] )?|[A-Z][a-z]{2} [ \d]\d \d{2}:\d{2}:\d{2} \S+ [^\s:]+: )?(?:[IWEF]\d{4} \d{2}:\d{2}:\d{2}\.\d+\s+\d+ [^\s\]]+\] )?`)
	// portMapRE: docker run -p8080:80 is a port, not a password
	portMapRE = regexp.MustCompile(`^[0-9.:]+(/(tcp|udp|sctp))?$`)
	// refNameRE: a quoted object name in an error message
	refNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

	// curl -u user:pass / --user user:pass
	userPassRE = regexp.MustCompile(`(?:^|\s)(?:-u|--user)(?:\s+|=)['"]?[^\s:'"]+:([^\s'"]+)`)
	mysqlRE    = regexp.MustCompile(`\b(?:mysql|mysqladmin|mysqldump|mariadb|mariadb-dump)\b`)
	mysqlPwRE  = regexp.MustCompile(`\s-p([^\s'"]+)`)
	sshpassRE  = regexp.MustCompile(`\bsshpass\b.*?\s-p\s*([^\s'"-][^\s'"]*)`)
	// user:password items of a chpasswd list (one line or "\n"-joined)
	chpasswdPairRE = regexp.MustCompile(`(?:^|[\s"'|,\[]|\\n)([A-Za-z_][A-Za-z0-9_.-]*):([^\s:'",\]|\\]+)`)

	// tokens inside URLs
	importURLRE    = regexp.MustCompile(`/v3/import/([A-Za-z0-9]+)`)
	elementalURLRE = regexp.MustCompile(`/elemental/registration/([^/\s"'?#&]+)`)
	signedParamRE  = regexp.MustCompile(`(?i)[?&](?:sig|signature|x-amz-signature|x-amz-credential|x-amz-security-token|token|access_token)=([^&\s"'#]+)`)
	// shapes the secret scan reports with high confidence
	rancherTokenRE = regexp.MustCompile(`\b(?:token-[a-z0-9]{5}|kubeconfig-u(?:ser)?-[a-z0-9]+):([a-z0-9]{50,64})\b`)
	jwtRE          = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`)
	awsKeyIDRE     = regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)

	urlTokenHintsRE = regexp.MustCompile(`(?i)/v3/import/|/elemental/registration/|[?&](?:sig|signature|x-amz-[a-z-]+|token|access_token)=`)
)

// lineMaskHints are lower-case substrings a line must contain to need
// masking. Every rule needs one: a credential key or flag contains one of
// the key words (pass, token, secret, key, cred, auth, user, config, ...;
// see sensitiveKeySuffixes), the other rules need a URL, a command name, an
// Authorization scheme or a known credential shape. Separators (":", "-")
// are not hints: every timestamped log line has them.
var lineMaskHints = []string{
	"pass", "pwd", "token", "secret", "key", "cred", "auth", "user", "custom", "manifest",
	"connection", "cloud", "config", "docker", "sig", "amz", "://", "mysql", "mariadb", "-u",
	"bearer", "basic", "private", "eyj", "akia", "asia", "/v3/import/", "/registration/",
}

func needsMask(s string) bool {
	l := strings.ToLower(s)
	for _, h := range lineMaskHints {
		if strings.Contains(l, h) {
			return true
		}
	}
	return false
}

// keepValue reports whether a value of a credential key is not a credential.
func keepValue(key, v string) bool {
	switch {
	case v == "" || v == RedactedValue || v == nullPlaceholder || strings.Contains(v, "***"):
		return true
	case strings.HasPrefix(v, "/"):
		return true // a file path
	case strings.HasPrefix(v, "$"):
		return true // ${VAR}, $(cmd), $VAR
	case strings.EqualFold(v, "<redacted>") || strings.EqualFold(v, "redacted"):
		return true
	case v == "true" || v == "false" || v == "null" || v == "|" || v == ">" || v == "|-" || v == ">-":
		return true
	}
	if _, refCapable := keyClass(key); refCapable && looksLikeRef(v) {
		return true
	}
	return false
}

// proseWords are values that make "key: value" an error message rather than
// a credential: "failed to refresh token: Unauthorized".
// authWords: values of an "auth" key that are not credentials (besides
// proseWords).
var authWords = map[string]bool{
	"none": true, "basic": true, "bearer": true, "true": true, "false": true,
	"required": true, "optional": true,
}

var proseWords = map[string]bool{
	"unauthorized": true, "invalid": true, "expired": true, "missing": true, "not": true,
	"required": true, "empty": true, "failed": true, "failure": true, "exit": true, "too": true,
	"unable": true, "error": true, "forbidden": true, "denied": true, "unknown": true, "none": true,
	"nil": true, "timeout": true, "rejected": true, "revoked": true, "malformed": true,
	"mismatch": true, "incorrect": true, "wrong": true, "bad": true, "cannot": true, "no": true,
	"is": true, "was": true, "has": true, "must": true, "should": true, "does": true, "could": true,
}

// valueSpan returns the bounds of the value starting at s[i]: the content
// between the quotes for a quoted value (up to the end of the line when the
// closing quote is missing), else the run up to the next delimiter.
func valueSpan(s string, i int) (start, end int, quoted bool) {
	if i >= len(s) {
		return i, i, false
	}
	switch {
	case strings.HasPrefix(s[i:], `\"`):
		if j := strings.Index(s[i+2:], `\"`); j >= 0 {
			return i + 2, i + 2 + j, true
		}
		return i + 2, len(s), true
	case s[i] == '"':
		for j := i + 1; j < len(s); j++ {
			if s[j] == '\\' {
				j++
				continue
			}
			if s[j] == '"' {
				return i + 1, j, true
			}
		}
		return i + 1, len(s), true
	case s[i] == '\'':
		for j := i + 1; j < len(s); j++ {
			if s[j] == '\'' {
				if j+1 < len(s) && s[j+1] == '\'' { // YAML '' escape
					j++
					continue
				}
				return i + 1, j, true
			}
		}
		return i + 1, len(s), true
	}
	j := i
	for j < len(s) && !strings.ContainsRune(" \t\"',;&}])\\", rune(s[j])) {
		j++
	}
	return i, j, false
}

// spanCache keeps valueSpan linear over a line: a value that is not masked
// is scanned again, and without the cache every nested key would rescan the
// rest of the value (a:b:c:... is quadratic).
type spanCache struct {
	runStart, runEnd int // an unquoted run without delimiters
	noClose          map[string]int
}

// span is valueSpan with the cache: inside a known run the end is known,
// and a closing quote missing after p is missing after any later position.
func (c *spanCache) span(s string, i int) (start, end int, quoted bool) {
	if i < len(s) && i >= c.runStart && i < c.runEnd && !strings.ContainsRune(`\"'`, rune(s[i])) {
		return i, c.runEnd, false
	}
	q := ""
	switch {
	case strings.HasPrefix(s[i:], `\"`):
		q = `\"`
	case i < len(s) && (s[i] == '"' || s[i] == '\''):
		q = s[i : i+1]
	}
	if q != "" {
		if p, ok := c.noClose[q]; ok && i >= p {
			return i + len(q), len(s), true
		}
	}
	start, end, quoted = valueSpan(s, i)
	switch {
	case !quoted:
		c.runStart, c.runEnd = i, end
	case end == len(s):
		if c.noClose == nil {
			c.noClose = map[string]int{}
		}
		c.noClose[q] = i
	}
	return start, end, quoted
}

// maskPairs masks key/value pairs found by keyRE. sensitive decides whether
// the value of a match is masked; a value that is not masked is scanned
// again, so a pair nested in it is found.
func maskPairs(s string, keyRE *regexp.Regexp, mask func(key, sep, val string, quoted bool) bool) string {
	var b strings.Builder
	var cache spanCache
	last, pos := 0, 0
	for pos < len(s) {
		loc := keyRE.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			break
		}
		key := s[pos+loc[2] : pos+loc[3]]
		sep := s[pos+loc[4] : pos+loc[5]]
		vpos := pos + loc[1]
		cs, ce, quoted := cache.span(s, vpos)
		if quoted && ce < len(s) && proseAfterName(s, key, sep, s[cs:ce], ce+1) {
			pos = vpos
			continue
		}
		if mask(key, sep, s[cs:ce], quoted) {
			b.WriteString(s[last:cs])
			b.WriteString(RedactedValue)
			last, pos = ce, ce
			continue
		}
		pos = vpos
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// proseAfterName: `token: "default" not found`, `kind Secret: "x" is
// invalid`: a quoted object name followed by an error phrase. Only after a
// token or secret key, which can name an object; a password-class key
// ("password: "hunter2" is invalid") never does.
func proseAfterName(s, key, sep, val string, after int) bool {
	if !strings.Contains(sep, ":") || !refNameRE.MatchString(val) || !nameLikeKey(key) {
		return false
	}
	rest := s[after:]
	for _, p := range []string{" is ", " not ", " was ", " already ", " has ", " does "} {
		if strings.HasPrefix(rest, p) {
			return true
		}
	}
	return false
}

// nameLikeKey: a key that may hold the name of a token or Secret.
func nameLikeKey(key string) bool {
	k := normalizeKey(key)
	for _, w := range []string{"pass", "pwd", "auth", "cred", "private", "key"} {
		if strings.Contains(k, w) {
			return false
		}
	}
	return strings.Contains(k, "token") || strings.Contains(k, "secret")
}

func maskFlagValue(name, _, val string, _ bool) bool {
	if !isSensitiveKey(name) && !flagWordRE.MatchString(name) {
		return false
	}
	// --client-ca-secret-name, --secret-ref: names of Secrets
	if hasAnySuffix(normalizeKey(name), referenceKeySuffixes) || notACredential(val) {
		return false
	}
	return !keepValue(name, val) && !strings.HasPrefix(val, "-") && !plainNumberRE.MatchString(val)
}

func maskKVValue(key, sep, val string, quoted bool) bool {
	if !isSensitiveKey(key) || keepValue(key, val) || notACredential(val) {
		return false
	}
	// "password":{"type":...}: a nested object or list, not a value
	if !quoted && (val == "{" || val == "[") {
		return false
	}
	// "token: Unauthorized" in an error message
	if !quoted && strings.Contains(sep, ":") && proseWords[strings.ToLower(val)] {
		return false
	}
	// "auth: basic", "auth: required": a scheme or setting, not a secret
	if normalizeKey(key) == "auth" && authWords[strings.ToLower(val)] {
		return false
	}
	return true
}

// maskLine masks one line of free text.
func maskLine(s string) string {
	if !needsMask(s) {
		return s
	}
	s = maskInlinePEM(s)
	s = maskKnownShapes(s)
	s = scrubURLCredentials(s)
	s = maskURLTokens(s)
	s = maskPairs(s, flagKeyRE, maskFlagValue)
	s = maskPairs(s, kvKeyRE, maskKVValue)
	s = maskCommandPasswords(s)
	s = replaceGroup(s, authzRE, func(m []string) (string, bool) {
		if strings.Contains(m[3], "***") {
			return "", false
		}
		// "Basic authentication", "basic constraints": a word is prose
		// unless the line sets an Authorization header
		if letterRE.MatchString(m[3]) && !strings.Contains(strings.ToLower(s), "authorization") {
			return "", false
		}
		return RedactedValue, true
	}, 3)
	return s
}

// maskInlinePEM masks the body of a private key that starts on this line:
// up to the END marker, or to the end of the line (JSON-escaped or cut).
func maskInlinePEM(s string) string {
	if !strings.Contains(s, "PRIVATE KEY-----") {
		return s
	}
	return replaceGroup(s, pemInlineRE, func(m []string) (string, bool) {
		if strings.TrimSpace(m[2]) == "" || m[2] == RedactedValue {
			return "", false
		}
		return RedactedValue, true
	}, 2)
}

// maskKnownShapes masks credentials recognisable by their shape alone
// (what the secret scan reports): Rancher API and kubeconfig tokens (the
// secret after the token name), JWTs and AWS access key IDs (except the
// documented ...EXAMPLE key).
func maskKnownShapes(s string) string {
	if strings.Contains(s, "token-") || strings.Contains(s, "kubeconfig-u") {
		s = replaceGroup(s, rancherTokenRE, func([]string) (string, bool) { return RedactedValue, true }, 1)
	}
	if strings.Contains(s, "eyJ") {
		s = jwtRE.ReplaceAllStringFunc(s, func(tok string) string {
			if secretscan.IsJWT(tok) {
				return RedactedValue
			}
			return tok
		})
	}
	if strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA") {
		s = awsKeyIDRE.ReplaceAllStringFunc(s, func(k string) string {
			if strings.HasSuffix(k, "EXAMPLE") {
				return k
			}
			return RedactedValue
		})
	}
	return s
}

func maskURLTokens(s string) string {
	if !urlTokenHintsRE.MatchString(s) {
		return s
	}
	mask := func(m []string) (string, bool) { return RedactedValue, !strings.Contains(m[1], "***") }
	s = replaceGroup(s, importURLRE, mask, 1)
	s = replaceGroup(s, elementalURLRE, mask, 1)
	return replaceGroup(s, signedParamRE, mask, 1)
}

// maskCommandPasswords masks passwords given to curl -u, mysql -p, sshpass
// -p and chpasswd.
func maskCommandPasswords(s string) string {
	mask := func(m []string) (string, bool) {
		v := m[1]
		if strings.Contains(v, "***") || plainNumberRE.MatchString(v) || strings.HasPrefix(v, "$") || portMapRE.MatchString(v) {
			return "", false
		}
		return RedactedValue, true
	}
	if strings.Contains(s, "-u") {
		s = replaceGroup(s, userPassRE, mask, 1)
	}
	if strings.Contains(s, "-p") {
		if mysqlRE.MatchString(s) {
			s = replaceGroup(s, mysqlPwRE, mask, 1)
		}
		if strings.Contains(s, "sshpass") {
			s = replaceGroup(s, sshpassRE, mask, 1)
		}
	}
	if strings.Contains(s, "chpasswd") {
		s = maskChpasswdPairs(s)
	}
	return s
}

// maskChpasswdPairs masks the password of every user:password item.
func maskChpasswdPairs(s string) string {
	return replaceGroup(s, chpasswdPairRE, func(m []string) (string, bool) {
		if strings.EqualFold(m[1], "chpasswd") || strings.Contains(m[2], "***") || strings.HasPrefix(m[2], "//") {
			return "", false
		}
		return RedactedValue, true
	}, 2)
}

// flagWordRE: flag names containing a credential word anywhere
// (--etcd-s3-secret-key-id, --registry-password-stdin). Their values are
// masked unless they are paths, references or plain numbers/durations
// (--token-auth-file=/etc/tokens.csv, --token-ttl=24h).
var (
	flagWordRE = regexp.MustCompile(`(?i)(token|secret|passw(or)?d|api-?key|access-?key|credential)`)
	// a number or a Go duration (24h, 2m0s, 1h30m)
	plainNumberRE = regexp.MustCompile(`^([0-9]+(\.[0-9]+)?|([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h|d))+)$`)
)

// textMasker masks consecutive lines of one text. It keeps the state of
// constructs that span lines: the body of a PEM private key and the list of
// a chpasswd block.
type textMasker struct {
	inPEM          bool
	chpasswdIndent int // indentation of the chpasswd line, -1 outside one
}

func newTextMasker() *textMasker { return &textMasker{chpasswdIndent: -1} }

func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }

// line masks one line. Inside a private key every body line becomes its log
// prefix (timestamp, syslog header) and indentation followed by "***"; no
// line is dropped.
func (m *textMasker) line(s string) string {
	if m.inPEM {
		// the state ends at the END line or at the first line that is no key
		// body; it has no line limit, so a key of any size is masked whole
		hasMarker := strings.Contains(s, "PRIVATE KEY-----")
		switch {
		case hasMarker && pemEndRE.MatchString(s):
			m.inPEM = false
			return s
		default:
			prefix := logPrefixRE.FindString(s)
			if sm := pemBodyRE.FindStringSubmatch(s[len(prefix):]); sm != nil {
				return prefix + sm[1] + RedactedValue
			}
			if strings.TrimSpace(s[len(prefix):]) == "" {
				return s
			}
			m.inPEM = false // not a key body: mask the line as usual
		}
	}
	if m.chpasswdIndent >= 0 {
		switch {
		case strings.TrimSpace(s) == "":
		case indentOf(s) > m.chpasswdIndent:
			s = maskChpasswdPairs(s)
		default:
			m.chpasswdIndent = -1
		}
	}
	if strings.Contains(s, "chpasswd") {
		m.chpasswdIndent = indentOf(s)
	}
	if strings.Contains(s, "PRIVATE KEY-----") && pemBeginRE.MatchString(s) {
		m.inPEM = true
	}
	if !needsMask(s) {
		return s
	}
	return maskLine(s)
}

// MaskText masks every line of a (multi-line) string.
func MaskText(s string) string {
	if !needsMask(s) {
		return s
	}
	if !strings.Contains(s, "\n") {
		return maskLine(s)
	}
	m := newTextMasker()
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = m.line(l)
	}
	return strings.Join(lines, "\n")
}

// replaceGroup replaces capture group g of every match for which fn returns
// a replacement.
func replaceGroup(s string, re *regexp.Regexp, fn func([]string) (string, bool), g int) string {
	idx := re.FindAllStringSubmatchIndex(s, -1)
	if idx == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range idx {
		m := make([]string, len(loc)/2)
		for i := range m {
			if loc[2*i] >= 0 {
				m[i] = s[loc[2*i]:loc[2*i+1]]
			}
		}
		rep, ok := fn(m)
		if !ok || loc[2*g] < 0 {
			continue
		}
		b.WriteString(s[last:loc[2*g]])
		b.WriteString(rep)
		last = loc[2*g+1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// maxMaskLine is the longest line kept whole in memory while masking a
// stream; longer lines are masked in chunks of about this size.
const maxMaskLine = 1 << 20

// maskCarryMax bounds the tail of a chunk carried into the next one: a chunk
// of an over-long line is cut after its last blank or , ; & " within this
// distance of the end, so a key=value near the cut is masked whole.
const maskCarryMax = 64 << 10

var (
	pemInlineBeginRE = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	pemMarkerStart   = [][]byte{[]byte("-----BEGIN "), []byte("-----END ")}
)

// chunkCut returns where to cut a chunk of an over-long line, or -1. The cut
// never splits a PEM marker: "-----BEGIN RSA PRIVATE KEY-----" has blanks.
func chunkCut(line []byte) int {
	from := len(line) - maskCarryMax
	if from < 0 {
		from = 0
	}
	cut := -1
	for j := len(line) - 1; j >= from; j-- {
		if cutAfter(line, j) {
			cut = j + 1
			break
		}
	}
	if cut < 0 {
		return -1
	}
	for _, m := range pemMarkerStart {
		w := cut - 64
		if w < 0 {
			w = 0
		}
		if k := bytes.LastIndex(line[w:cut], m); k >= 0 {
			k += w
			if !bytes.Contains(line[k+len(m):cut], []byte("-----")) {
				if k == 0 {
					return -1
				}
				cut = k
			}
		}
	}
	return cut
}

// cutAfter: a chunk may end after line[j] when it ends a word or a pair: a
// blank, , ; & or a closing quote. Never right after a key separator
// ("password: ", `"password":"`) or a quoted key (`"password"`), which
// would part the key from its value.
func cutAfter(line []byte, j int) bool {
	prevSep := j > 0 && (line[j-1] == ':' || line[j-1] == '=')
	switch line[j] {
	case ',', ';', '&':
		return true
	case ' ', '\t':
		return !prevSep
	case '"':
		return !prevSep && (j+1 >= len(line) || line[j+1] != ':')
	}
	return false
}

// openInlineKey reports whether an inline private key is still open at the
// end of s (a BEGIN marker after the last END), given whether it was open
// at the start.
func openInlineKey(s string, open bool) bool {
	if !strings.Contains(s, "PRIVATE KEY-----") {
		return open
	}
	b, e := -1, -1
	if locs := pemInlineBeginRE.FindAllStringIndex(s, -1); locs != nil {
		b = locs[len(locs)-1][0]
	}
	if locs := pemEndRE.FindAllStringIndex(s, -1); locs != nil {
		e = locs[len(locs)-1][0]
	}
	if b < 0 && e < 0 {
		return open
	}
	return b > e
}

// CopyMasked copies r to w line by line through a textMasker. Memory is
// bounded by maxMaskLine plus maskCarryMax; the stream is never buffered as
// a whole. An over-long line is masked in chunks; a private key that one
// chunk opens is masked in the next ones up to its END marker.
func CopyMasked(w io.Writer, r io.Reader) (int64, error) {
	br := bufio.NewReaderSize(r, maxMaskLine)
	bw := bufio.NewWriterSize(w, 64*1024)
	m := newTextMasker()
	var n int64
	var carry []byte
	cont, inKey := false, false // the chunk continues a line; a key is open
	write := func(chunk []byte, final bool) error {
		body := bytes.TrimSuffix(chunk, []byte("\n"))
		s := string(body)
		masked := s
		switch {
		case cont && inKey:
			if loc := pemEndRE.FindStringIndex(s); loc != nil {
				head := ""
				if loc[0] > 0 {
					head = RedactedValue
				}
				m.inPEM = false
				rest := s[loc[1]:]
				masked = head + s[loc[0]:loc[1]] + m.line(rest)
				inKey = openInlineKey(rest, false)
			} else if s != "" {
				masked = RedactedValue
			}
		default:
			masked = m.line(s)
			inKey = openInlineKey(s, cont && inKey)
		}
		cont = !final
		if final {
			inKey = false
		}
		out := chunk
		if masked != s {
			out = append([]byte(masked), chunk[len(body):]...)
		}
		k, err := bw.Write(out)
		n += int64(k)
		return err
	}
	for {
		line, err := br.ReadSlice('\n')
		if len(carry) > 0 {
			line = append(carry, line...)
			carry = nil
		}
		if err == bufio.ErrBufferFull {
			// cut near the end; the rest goes with the next chunk
			if cut := chunkCut(line); cut >= 0 {
				carry = append([]byte(nil), line[cut:]...)
				line = line[:cut]
			}
		}
		if len(line) > 0 {
			if werr := write(line, err != bufio.ErrBufferFull); werr != nil {
				return n, werr
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF {
			if len(carry) > 0 {
				if werr := write(carry, true); werr != nil {
					return n, werr
				}
			}
			return n, bw.Flush()
		}
		if err != nil {
			_ = bw.Flush()
			return n, err
		}
	}
}
