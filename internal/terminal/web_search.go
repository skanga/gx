package terminal

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"gx/internal/model"
	"gx/internal/workspace"
)

type searchSite struct{ host, word, name string }

var searchSites = []searchSite{
	{"github.com", "github", "GitHub"}, {"gitlab.com", "gitlab", "GitLab"},
	{"stackoverflow.com", "stackoverflow", "Stack Overflow"}, {"reddit.com", "reddit", "Reddit"},
	{"wikipedia.org", "wikipedia", "Wikipedia"}, {"youtube.com", "youtube", "YouTube"},
	{"arxiv.org", "arxiv", "arXiv"}, {"news.ycombinator.com", "hackernews", "Hacker News"},
	{"pypi.org", "", "PyPI"}, {"npmjs.com", "", "npm"},
}

func siteFromHost(host string) searchSite {
	host = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(host)), "www.")
	for _, site := range searchSites {
		if site.host == host {
			return site
		}
	}
	return searchSite{host: host, name: statusLine(host, 100)}
}

var searchQuotes = strings.NewReplacer("\"", "", "“", "", "”", "")

type searchDisplay struct {
	site, query, status, repeat string
}

func webSearchLabel(call model.Call, status string) (site, row string) {
	d := searchDetails(call, status)
	return d.site, d.render(false, false, "", 0)
}

func searchDetails(call model.Call, status string) searchDisplay {
	var args struct {
		Query   string
		Allowed json.RawMessage `json:"allowed_domains"`
		Include json.RawMessage `json:"include_domains"`
	}
	_ = json.Unmarshal([]byte(call.Arguments), &args)
	raw := args.Allowed
	if call.HostedName == "exa_search" {
		raw = args.Include
	} else if call.HostedName != "" {
		raw = nil
	}
	var domains []string
	var sites []string
	selected := map[string]bool{}
	add := func(s searchSite) {
		if s.name != "" && !selected[s.host] {
			sites = append(sites, s.name)
			selected[s.host] = true
			if s.word != "" {
				selected[s.word] = true
			}
		}
	}
	if json.Unmarshal(raw, &domains) == nil {
		for _, host := range domains {
			add(siteFromHost(host))
		}
	}
	words := strings.Fields(searchQuotes.Replace(model.SafeCallText(args.Query, 16384)))
	if len(sites) == 0 {
		for _, w := range words {
			if host, ok := strings.CutPrefix(strings.ToLower(w), "site:"); ok {
				add(siteFromHost(strings.TrimRight(host, "/")))
				if len(sites) > 0 {
					break
				}
			}
		}
	}
	if len(sites) == 0 {
	infer:
		for _, w := range words {
			for _, site := range searchSites {
				if strings.EqualFold(w, site.word) {
					add(site)
					break infer
				}
			}
		}
	}
	var plain, kept []string
	for _, w := range words {
		lower := strings.ToLower(w)
		if strings.HasPrefix(lower, "site:") || w == "OR" || w == "AND" {
			continue
		}
		plain = append(plain, w)
		if !selected[lower] {
			kept = append(kept, w)
		}
	}
	if len(kept) == 0 {
		kept = plain
	}
	query := statusLine(strings.Join(kept, " "), 4096)
	site := strings.Join(sites, ", ")
	if site == "" {
		site = "the web"
	}
	return searchDisplay{site: site, query: query, status: status}
}

// Keep the site beside the query when it disappears from a narrow header.
func (d searchDisplay) render(grouped, mixed bool, header string, width int) string {
	verb, words, tail := "Searched ", d.query, d.repeat
	if d.status == "started" {
		verb = "Searching "
	}
	if d.status != "started" && d.status != "completed" {
		verb = "Couldn't search "
	} else if !grouped {
		if words != "" {
			verb += d.site + " for "
		}
	} else {
		if !mixed {
			verb = ""
		}
		if words != "" && d.site != "the web" && !headerNamesSite(header, d.site) {
			tail = " · " + d.site + tail
		}
	}
	if words == "" {
		words = d.site
	}
	full := verb + words + tail
	if width <= 0 || blockWidth(full) <= width {
		return full
	}
	if blockWidth(tail)*2 > width {
		return clipPanelText(full, width-1) + "…"
	}
	room := width - blockWidth(verb+tail) - 1
	if room < 1 {
		return clipPanelText(full, width-1) + "…"
	}
	return verb + clipSearchWords(words, room) + "…" + tail
}

func headerNamesSite(header, site string) bool {
	for _, verb := range []string{"earched ", "earching "} {
		if _, rest, ok := strings.Cut(header, verb+site); ok && (rest == "" || strings.ContainsAny(rest[:1], " ,\n")) {
			return true
		}
	}
	return false
}

// Prefer complete words and balanced parenthetical phrases. When no
// complete phrase fits, show as much of the first one as possible.
func clipSearchWords(words string, room int) string {
	cut := clipPanelText(words, room)
	depth, end := 0, 0
	for i, r := range words {
		if i > len(cut) {
			break
		}
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ' ':
			if depth == 0 {
				end = i
			}
		}
	}
	if end > 0 {
		whole := strings.TrimRight(words[:end], ",;:- ")
		for {
			i := strings.LastIndexByte(whole, ' ')
			if i < 0 {
				break
			}
			switch strings.ToLower(whole[i+1:]) {
			case "a", "an", "the", "and", "or", "for", "of", "to", "in", "on", "with", "by", "from", "at", "as", "vs", "via", "behind":
				whole = strings.TrimRight(whole[:i], ",;:- ")
			default:
				return whole
			}
		}
		if whole != "" {
			return whole
		}
	}
	return strings.TrimRight(cut, " ")
}

// Replay the assistant text and hosted calls in their saved stream order.
func (t *Terminal) replayGatewayParts(parts []json.RawMessage, remaining string) {
	walkGatewayParts(parts, remaining, func(text string) {
		t.flushGroup()
		t.replayAssistant(text)
	}, func(call model.Call, status string) {
		t.observeTool(call, "", status, "", nil, false)
	})
}

func walkGatewayParts(parts []json.RawMessage, remaining string, showText func(string), showSearch func(model.Call, string)) {
	calls := map[string]model.Call{}
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			showText(text.String())
			text.Reset()
		}
	}
	for _, raw := range parts {
		var p struct {
			Type, Text, ToolName, ToolCallID string
			Input                            json.RawMessage
			Output                           model.GatewayResultOutput
		}
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		switch p.Type {
		case "text":
			if !strings.HasPrefix(remaining, p.Text) && strings.HasPrefix(remaining, "\n\n"+p.Text) {
				if text.Len() > 0 {
					text.WriteString("\n\n")
				}
				remaining = remaining[2:]
			}
			if rest, ok := strings.CutPrefix(remaining, p.Text); ok {
				text.WriteString(p.Text)
				remaining = rest
			}
		case "tool-call":
			if !model.IsProviderSearchAlias(p.ToolName) {
				continue
			}
			calls[p.ToolCallID] = model.Call{ID: p.ToolCallID, Name: "web_search", HostedName: p.ToolName, Arguments: string(p.Input)}
		case "tool-result":
			if call, ok := calls[p.ToolCallID]; ok {
				flush()
				showSearch(call, p.Output.ToolStatus())
				delete(calls, p.ToolCallID)
			}
		}
	}
	// A recovered or truncated step may have only tool parts. Keep the
	// assistant text even if the replay envelope omits its final segment.
	text.WriteString(remaining)
	flush()
}

// Preserve the row indexes for this transcript entry when later calls join its group.
func (g toolGroup) webLayout(shown string, other func(int) string) func(int) string {
	fetchLine := make(map[int]bool)
	searches := map[int]searchDisplay{}
	mixed := len(g.rows) != len(g.webRows)
	summary := g.summary(false)
	type fetchLayout struct {
		host  string
		pages fetchPages
	}
	fetches := map[int]fetchLayout{}
	byRow := map[int]string{}
	for host, pages := range g.fetches {
		byRow[pages.index] = host
	}
	header := len(g.rows) > 1
	line := 0
	if header {
		line++
	}
	for i, row := range g.rows {
		if host, ok := byRow[i]; ok {
			pages := *g.fetches[host]
			pages.paths = slices.Clone(pages.paths)
			fetches[line] = fetchLayout{host, pages}
		}
		if search, ok := g.webRows[i]; ok {
			searches[line] = search
		} else if g.fetchRows[i] {
			fetchLine[line] = true
		}
		line += 1 + strings.Count(row, "\n")
	}
	return func(width int) string {
		text := shown
		if other != nil {
			text = other(width)
		}
		if width < 4 {
			return text
		}
		rows := strings.Split(text, "\n")
		for i, f := range fetches {
			if i < len(rows) {
				marker, _, _ := strings.Cut(rows[i], " ")
				rows[i] = marker + " " + f.pages.label(f.host, width)
			}
		}
		for i := range fetchLine {
			if i < len(rows) && blockWidth(rows[i]) > width {
				rows[i] = strings.TrimRight(clipPanelText(rows[i], width-1), " ") + "…"
			}
		}
		if len(searches) > 0 {
			drawn := summary.line(width)
			for i, search := range searches {
				if i < len(rows) {
					marker, _, _ := strings.Cut(rows[i], " ")
					rows[i] = marker + " " + search.render(header, mixed, drawn, width-blockWidth(marker+" "))
				}
			}
		}
		return strings.Join(rows, "\n")
	}
}

func (t *Terminal) savedWebQuery(c model.Call) (string, string) {
	if c.Name != "read_tool_result" || t.Agent == nil || t.Agent.Session == nil {
		return "", ""
	}
	args, err := workspace.ParseResultSelector(c)
	if err != nil {
		return "", ""
	}
	q := strings.TrimSpace(args.Query)
	h := args.Handle
	if q == "" || !t.Agent.Session.HasGatewayResult(h) {
		return "", ""
	}
	q = statusLine(q, 256)
	if strings.Contains(q, `"`) {
		q = "“" + q + "”"
	} else {
		q = `"` + q + `"`
	}
	return h, q
}

// Only show search input fields. Provider metadata and result bodies may
// contain private replay tokens or large documents.
func searchArguments(call model.Call) []string {
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return nil
	}
	var rows []string
	for _, key := range []string{"query", "include_domains", "exclude_domains", "allowed_domains", "num_results", "max_results"} {
		raw, ok := args[key]
		if !ok {
			continue
		}
		var value string
		if json.Unmarshal(raw, &value) != nil {
			compact, err := json.Marshal(raw)
			if err != nil {
				continue
			}
			value = string(compact)
		}
		rows = append(rows, key+": "+model.SafeCallText(value, 16384))
	}
	return rows
}

// Project the pending queries without counting them as completed calls.
// Resize callbacks retain their own copy as results arrive.
func (g toolGroup) withPendingSearches() toolGroup {
	g.rows = slices.Clone(g.rows)
	g.order = slices.Clone(g.order)
	g.webRows = maps.Clone(g.webRows)
	g.webQueries = maps.Clone(g.webQueries)
	g.counts = maps.Clone(g.counts)
	if c := g.counts["web_search"]; c != nil {
		count := *c
		g.counts["web_search"] = &count
	}
	for _, c := range g.pendingWeb {
		g.add(c, "", "completed", "", nil)
		index := g.webQueries[c.HostedName+"\x00"+c.Arguments].index
		search := g.webRows[index]
		search.status = "started"
		g.webRows[index] = search
		g.rows[index] = search.render(false, false, "", 0)
	}
	return g
}
