package terminal

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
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
		row := "Fetched " + label
		if width <= 0 || blockWidth(row)+2 <= width || skip+1 == len(names) {
			return row
		}
	}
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
		if i := slices.Index(group.paths, path); i >= 0 {
			group.paths = slices.Delete(group.paths, i, i+1)
		}
		group.paths = append(group.paths, path)
		group.calls++
		g.fetchRows[group.index] = true
		g.rows[group.index] = group.label(host, 0)
		return
	}
	g.fetchRows[len(g.rows)] = true
	g.rows = append(g.rows, fetchRow(host, path, status))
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
	case "denied":
		verb = "Denied"
	}
	return verb + " " + label
}
