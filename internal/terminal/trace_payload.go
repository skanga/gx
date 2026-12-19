package terminal

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/session"
)

// Match against the original payload so a cut in the middle of a credential
// cannot hide its prefix from the masker. Each expression captures the value.
const traceBreak = `(?:\r?\n|\\r\\n|\\n)(?:[ \t]|\\t)*`
const traceWord = `[a-zA-Z0-9_./+=-]+`

var traceContinuation = regexp.MustCompile(`^(?:` + traceBreak + traceWord + `)+`)

var traceSecrets = []*regexp.Regexp{
	regexp.MustCompile(`(?i)authorization:[ \t]*((?:bearer|basic)[ \t]+[^\s,"';}]+)`),
	regexp.MustCompile(`(?s)(-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$))`),
	regexp.MustCompile(`(?i)(?:[a-z0-9_.-]*(?:api[_-]?key|token|password|secret|private_key|access_key)[a-z0-9_.-]*|passwd|database_url)["']?\s*[:=]\s*(\\"(?:[^"\\]|\\[^"])*(?:\\"|$)|"(?:\\.|[^"\\])*(?:"|$)|'[^']*(?:'|$)|[^\s,"';}]+)`),
	regexp.MustCompile(`(?i)bearer[ \t]+(` + traceWord + `)`),
	regexp.MustCompile(`((?:sk-|sk_live_|pk_live_|github_pat_|xox[bp]-|gh[pousr]_|vcp_|AKIA|ASIA|AIDA|AGPA|AROA|ANPA)[a-zA-Z0-9_-]+)`),
	regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://([^\s/@]+:[^\s/@]+)@`),
}

var traceQueryValue = regexp.MustCompile(`[?&]([^=?&#\s"']+)=([^&#\s"'<>]+)`)
var secretQueryKey = regexp.MustCompile(`(?i)^sig$|password|passwd|token|api[_-]?key|secret|authorization|cookie|signature|credential|access_key|private_key`)

type traceSpan struct{ start, end int }

func traceSecretSpans(s string) []traceSpan {
	var spans []traceSpan
	for _, m := range traceQueryValue.FindAllStringSubmatchIndex(s, -1) {
		key, err := url.QueryUnescape(s[m[2]:m[3]])
		if err == nil && secretQueryKey.MatchString(key) {
			spans = append(spans, traceSpan{m[4], m[5]})
		}
	}
	for _, re := range traceSecrets {
		for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
			start, end := m[2], m[3]
			if q := s[start]; q == '"' || q == '\'' {
				start++
				if end > start && s[end-1] == q {
					end--
				}
			}
			spans = append(spans, traceSpan{start, end})
		}
	}
	slices.SortFunc(spans, func(a, b traceSpan) int { return a.start - b.start })
	merged := spans[:0]
	for _, span := range spans {
		n := len(merged)
		if n > 0 && span.end <= merged[n-1].end {
			continue
		}
		if more := traceContinuation.FindStringIndex(s[span.end:]); more != nil {
			span.end += more[1]
		}
		if n > 0 && span.start <= merged[n-1].end {
			merged[n-1].end = span.end
		} else {
			merged = append(merged, span)
		}
	}
	return merged
}

func maskedTraceSlice(s string, start, end int, spans []traceSpan) string {
	var b strings.Builder
	pos := start
	for _, span := range spans {
		if span.start >= end {
			break
		}
		if span.end <= pos {
			continue
		}
		if span.start >= pos || pos == start {
			b.WriteString(s[pos:max(pos, span.start)])
			b.WriteString("[redacted]")
		}
		pos = min(span.end, end)
	}
	b.WriteString(s[pos:end])
	out := b.String()
	if utf8.ValidString(out) {
		return out
	}
	var valid strings.Builder
	const hex = "0123456789abcdef"
	for len(out) > 0 {
		r, n := utf8.DecodeRuneInString(out)
		if r == utf8.RuneError && n == 1 {
			valid.WriteString(`\x`)
			valid.WriteByte(hex[out[0]>>4])
			valid.WriteByte(hex[out[0]&15])
		} else {
			valid.WriteString(out[:n])
		}
		out = out[n:]
	}
	return valid.String()
}

func traceContent(body string) string {
	s := body
	if strings.HasPrefix(s, "<path>") {
		_, rest, ok := strings.Cut(s, "</path>")
		if !ok {
			return body
		}
		s = strings.TrimLeft(rest, "\r\n")
	}
	if strings.HasPrefix(s, "<content>") && strings.HasSuffix(s, "</content>") {
		return strings.Trim(s[len("<content>"):len(s)-len("</content>")], "\r\n")
	}
	return body
}

type traceExcerpt struct {
	head, tail     string
	total, omitted int
}

func toolExcerpt(s string, limit int, keepTail bool) traceExcerpt {
	if s == "" {
		return traceExcerpt{}
	}
	head, tail := min(len(s), limit), len(s)
	if keepTail && len(s) > limit {
		head = limit / 2
		tail = len(s) - limit/2
		// A retained tail starts after the run that the cut split.
		for tail < len(s) && traceTokenByte(s[tail-1]) && traceTokenByte(s[tail]) {
			tail++
		}
	}
	for head > 0 && head < len(s) && !utf8.RuneStart(s[head]) {
		head--
	}
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	spans := traceSecretSpans(s)
	return traceExcerpt{maskedTraceSlice(s, 0, head, spans), maskedTraceSlice(s, tail, len(s), spans), len(s), tail - head}
}

func traceTokenByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("_-+/=", b) >= 0
}

func (r traceCall) withPayload(op *session.Operation, failure bool) traceCall {
	if op.Call.Name == "web_fetch" {
		return r
	}
	argsLimit, resultLimit := 1200, 2000
	if failure {
		argsLimit, resultLimit = 8192, 8192
	}
	args := toolExcerpt(op.Call.Arguments, argsLimit, failure)
	result := toolExcerpt(traceContent(op.Result), resultLimit, failure)
	r.Args, r.ArgsTail, r.ArgsBytes, r.ArgsOmitted = args.head, args.tail, args.total, args.omitted
	r.ResultBytes = result.total
	if r.Outcome == "succeeded" {
		for _, line := range strings.Split(result.head, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line == ":" {
				continue
			}
			end := min(180, len(line))
			for end < len(line) && !utf8.RuneStart(line[end]) {
				end--
			}
			r.ResultPreview = line[:end]
			break
		}
	} else {
		r.Result, r.ResultTail, r.ResultOmitted = result.head, result.tail, result.omitted
	}
	return r
}
