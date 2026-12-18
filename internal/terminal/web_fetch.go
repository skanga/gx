package terminal

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gx/internal/model"
)

var fetchScheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.\-]*://`)

// Preserve the spelling of the page in the URL. Decoding escaped delimiters
// would change which part of the path the user sees.
func fetchPage(arguments string) (host, page string) {
	var a struct{ URL string }
	_ = json.Unmarshal([]byte(arguments), &a)
	return fetchTarget(a.URL)
}

func fetchTarget(raw string) (host, page string) {
	raw = strings.TrimSpace(raw)
	prefix := fetchScheme.FindString(raw)
	body := raw[len(prefix):]
	authority, tail := body, ""
	if i := strings.IndexAny(body, "/?#"); i >= 0 {
		authority, tail = body[:i], body[i:]
	}
	validScheme := strings.EqualFold(prefix, "https://") || strings.EqualFold(prefix, "http://")
	u, err := url.Parse(prefix + authority)
	if validScheme && err == nil && u.Hostname() != "" && !strings.HasSuffix(u.Host, ":") && !strings.Contains(authority, "\\") {
		path, _, _ := strings.Cut(tail, "?")
		path, _, _ = strings.Cut(path, "#")
		return terminalFieldText(u.Host), terminalFieldText(strings.Trim(path, "/"))
	}
	if at := strings.LastIndexByte(body, '@'); at >= 0 {
		body = "[redacted]@" + body[at+1:]
	} else {
		from := 0
		if strings.HasPrefix(authority, "[") {
			from = strings.IndexByte(authority, ']') + 1
		}
		if offset := strings.IndexByte(authority[from:], ':'); offset >= 0 {
			colon := from + offset
			if strings.Trim(authority[colon+1:], "0123456789") != "" {
				body = authority[:colon+1] + "[redacted]" + tail
			}
		}
	}
	return "", terminalFieldText(prefix + redactFetchQuery(body))
}

func redactFetchQuery(body string) string {
	head, rest, ok := strings.Cut(body, "?")
	if !ok {
		return body
	}
	query, fragment, hasFragment := strings.Cut(rest, "#")
	fields := strings.Split(query, "&")
	for i, field := range fields {
		key, _, hasValue := strings.Cut(field, "=")
		if !hasValue {
			continue
		}
		decoded, err := url.QueryUnescape(key)
		if err != nil {
			// A malformed escape must not expose a credential in the same field.
			fields[i] = key + "=[redacted]"
			continue
		}
		lower := strings.ToLower(decoded)
		if lower == "sig" || slices.ContainsFunc(fetchSecretKeys, func(s string) bool { return strings.Contains(lower, s) }) {
			fields[i] = key + "=[redacted]"
		}
	}
	label := head + "?" + strings.Join(fields, "&")
	if hasFragment {
		label += "#" + fragment
	}
	return label
}

var fetchSecretKeys = []string{"password", "passwd", "token", "api_key", "apikey", "secret", "authorization", "cookie", "signature", "credential", "access_key", "private_key"}

func terminalFieldText(text string) string {
	var b strings.Builder
	for _, r := range text {
		if unicode.IsControl(r) {
			fmt.Fprintf(&b, "\\x%02x", r)
		} else if unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029 {
			fmt.Fprintf(&b, "\\u{%x}", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type fetchPages struct {
	index, calls int
	running      bool
	paths        []string
}

func (p fetchPages) label(host string, width int) string {
	names := make([]string, len(p.paths))
	for i, path := range p.paths {
		names[i] = path
		parts := strings.Split(path, "/")
		for n := 1; n < len(parts); n++ {
			suffix := strings.Join(parts[len(parts)-n:], "/")
			unique := true
			for j, other := range p.paths {
				if i != j && (other == suffix || strings.HasSuffix(other, "/"+suffix)) {
					unique = false
					break
				}
			}
			if unique {
				names[i] = suffix
				break
			}
		}
		if names[i] == "" {
			names[i] = host
		}
	}
	for skip := 0; ; skip++ {
		label := strings.Join(names[skip:], ", ")
		if skip > 0 {
			label = fmt.Sprintf("+%d, %s", skip, label)
		}
		if len(names) != 1 || names[0] != host {
			label += " · " + host
		}
		if len(names) == 1 && p.calls > 1 {
			label += fmt.Sprintf(" · %d calls", p.calls)
		}
		verb := "Fetched "
		if p.running {
			verb = "Fetching "
		}
		row := verb + label
		if width <= 0 || blockWidth(row)+2 <= width || skip+1 == len(names) {
			return row
		}
	}
}

func (p *fetchPages) addPage(path string) {
	if i := slices.Index(p.paths, path); i >= 0 {
		p.paths = slices.Delete(p.paths, i, i+1)
	}
	p.paths = append(p.paths, path)
	p.calls++
}

// Preview the combined row at every width without committing the new page
// until the fetch succeeds. A denial or cancellation gets its own row.
func (t *Terminal) previewFetch(host, page string) {
	group := t.group.fetches[host]
	if group == nil || t.viewerOpen {
		return
	}
	preview := *group
	preview.paths = slices.Clone(group.paths)
	preview.addPage(page)
	preview.running = true
	t.group.fetches[host] = &preview
	t.previewRow(group.index, preview.label(host, 0))
	t.group.fetches[host] = group
}

func (g *toolGroup) addFetch(host, path, status string) {
	if g.fetchRows == nil {
		g.fetchRows = make(map[int]bool)
	}
	if host != "" && status == "completed" {
		if g.fetches == nil {
			g.fetches = make(map[string]*fetchPages)
		}
		group := g.fetches[host]
		if group == nil {
			group = &fetchPages{index: len(g.rows)}
			g.fetches[host] = group
			g.rows = append(g.rows, "")
		}
		group.addPage(path)
		g.fetchRows[group.index] = true
		g.rows[group.index] = group.label(host, 0)
		return
	}
	g.fetchRows[len(g.rows)] = true
	row := fetchRow(host, path, status)
	g.rows = append(g.rows, row)
	if status == "cancelled" {
		g.cancelledCalls++
		g.cancellationNotices = append(g.cancellationNotices, "▪ "+row+cancellationFollowUp)
	}
}

func fetchTranscriptRow(arguments, status string) string {
	host, page := fetchPage(arguments)
	if status == "" {
		status = "started"
	}
	return "● " + fetchRow(host, page, status)
}

func fetchRow(host, path, status string) string {
	label := path
	if host != "" {
		label = host
		if path != "" {
			label = path[strings.LastIndex(path, "/")+1:] + " · " + host
		}
	}
	if label == "" {
		label = "page"
	}
	verb := "Couldn't fetch"
	switch status {
	case "started":
		verb = "Fetching"
	case "completed":
		verb = "Fetched"
	case "cancelled":
		verb = "Cancelled"
	case "denied":
		verb = "Denied"
	}
	return verb + " " + label
}

// A reply can flush the group before the turn ends. Retain its display
// position until another tool starts or the turn confirms this was last.
type fetchFailure struct {
	reason string
	group  *toolGroup
}

func fetchFailedStatus(status string) bool {
	return status == "error" || status == "failed" || status == "invalid"
}

func lastToolBeforeSummary(messages []model.Message) bool {
	for i, m := range messages {
		if i > 0 && (m.Role == "user" || m.Role == "tool" || len(m.Calls) > 0) {
			return false
		}
		if m.TurnSummary != nil {
			return true
		}
	}
	return false
}

func fetchReason(result string) string {
	line := strings.TrimSpace(result)
	if strings.HasPrefix(line, "{") {
		var envelope struct {
			Error   json.RawMessage
			Message string
		}
		if json.Unmarshal([]byte(line), &envelope) != nil {
			return ""
		}
		line = envelope.Message
		if len(envelope.Error) > 0 && json.Unmarshal(envelope.Error, &line) != nil {
			var failure struct {
				Message string
				Details struct{ Status int }
			}
			if json.Unmarshal(envelope.Error, &failure) != nil {
				return ""
			}
			line = failure.Message
			if code := failure.Details.Status; code >= 100 && code <= 599 && line == "web_fetch received non-success HTTP status" {
				line = fmt.Sprintf("web_fetch target returned HTTP %d", code)
			}
		}
	}
	line, _, _ = strings.Cut(strings.TrimSpace(line), "\n")
	for _, sep := range []string{". ", "! ", "? "} {
		line, _, _ = strings.Cut(line, sep)
	}
	if strings.Contains(line, "://") {
		return ""
	}
	return statusLine(model.RedactDiagnostic(strings.TrimRight(line, ".")), 160)
}

func (g *toolGroup) explainFetchFailure(reason string) {
	if i := len(g.rows) - 1; reason != "" && g.fetchRows[i] {
		g.rows[i] += " · " + reason
		g.endingFailures++
	}
}

func (t *Terminal) finishToolTurn() {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.lastFetchFailure
	t.lastFetchFailure = nil
	if f != nil {
		group := f.group
		if group == nil {
			group = &t.group
		}
		group.explainFetchFailure(f.reason)
		if group.published && group.entry < len(t.display.entries) {
			t.publishToolGroupLocked(group)
		}
	}
	t.flushGroupLocked()
}
