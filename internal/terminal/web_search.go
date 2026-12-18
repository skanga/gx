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

func webSearchLabel(call model.Call, status string) (site, row string) {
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
	site = strings.Join(sites, ", ")
	if site == "" {
		site = "the web"
	}
	verb := "Searched "
	switch status {
	case "started":
		verb = "Searching "
	case "completed":
	default:
		if query != "" {
			return site, "Couldn't search " + query
		}
		return site, "Couldn't search " + site
	}
	row = verb + site
	if query != "" {
		row += " for " + query
	}
	return site, row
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
		if g.webRows[i] || g.fetchRows[i] {
			fetchLine[line] = g.fetchRows[i]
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
			if i >= len(rows) || blockWidth(rows[i]) <= width {
				continue
			}
			full := rows[i]
			cut := clipPanelText(full, width-1)
			if pos := strings.LastIndexByte(cut, ' '); !fetchLine[i] && pos > 2 && full[len(cut)] != ' ' {
				// Keep a whole word when the query has room for one.
				lead := strings.Index(full, " for ")
				if lead < 0 || pos > lead+4 {
					cut = cut[:pos]
				}
			}
			rows[i] = strings.TrimRight(cut, " ") + "…"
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
	}
	if len(g.rows) == 1 && strings.HasPrefix(g.rows[0], "Searched ") {
		g.rows[0] = "Searching " + strings.TrimPrefix(g.rows[0], "Searched ")
	}
	return g
}
