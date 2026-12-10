package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/retrieval"
)

// ToolboxActivity describes a lookup or MCP call for the terminal and ask views.
// Key identifies the lookup independently of its printable label.
type ToolboxActivity struct {
	Kind, Key, Verb, Subject string
}

func DescribeToolboxActivity(call model.Call, status, result string) (ToolboxActivity, bool) {
	if strings.HasPrefix(call.Name, "mcp_") {
		verb := "Couldn't use"
		switch status {
		case "started":
			verb = "Using"
		case "completed":
			verb = "Used"
		case "denied":
			verb = "Didn't use"
		case "cancelled", "interrupted":
			verb = "Cancelled using"
		}
		return ToolboxActivity{"mcp", call.Name, verb, mcpSubject(call, result)}, true
	}
	if call.Name != "toolbox" {
		return ToolboxActivity{}, false
	}
	var args struct {
		Open, Kind, Server string
		Search             *string
	}
	if json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return ToolboxActivity{}, false
	}
	if args.Search != nil {
		verb := "Searched toolbox"
		if status == "started" {
			verb = "Searching toolbox"
		}
		return ToolboxActivity{"toolbox search", args.Server + ":" + *args.Search, verb, *args.Search}, true
	}
	if args.Open == "" {
		return ToolboxActivity{}, false
	}
	kind := "tool open"
	if args.Kind == "skill" || (args.Kind == "" && (filepath.IsAbs(args.Open) || strings.HasPrefix(args.Open, "skill:") || IsSkillContent(result))) {
		kind = "skill open"
	}
	verb := "Opened"
	if status == "started" {
		verb = "Opening"
	}
	return ToolboxActivity{kind, args.Open, verb, args.Open}, true
}

type toolboxSearch struct {
	cursor string
	query  string
	limit  int
	server string
	skills []Skill
}

func (w *Workspace) prepareToolbox(call model.Call, skills []Skill) (*Action, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		return nil, err
	}
	action := ""
	for _, k := range []string{"search", "open", "run"} {
		if _, ok := args[k]; ok {
			if action != "" {
				return nil, errors.New("toolbox takes exactly one of open, run, or search")
			}
			action = k
		}
	}
	if action == "" {
		return nil, errors.New("toolbox needs one of open, run, or search")
	}
	allowed := map[string]string{"search": "search server limit cursor", "open": "open resource offset kind", "run": "run arguments"}
	for k, v := range args {
		if !slices.Contains(strings.Fields(allowed[action]), k) || string(v) == "null" {
			return nil, fmt.Errorf("invalid toolbox %s argument %q", action, k)
		}
	}
	var target string
	if err := json.Unmarshal(args[action], &target); err != nil {
		return nil, err
	}
	stringsArg := map[string]string{}
	for _, k := range []string{"server", "cursor", "resource", "kind"} {
		if v, ok := args[k]; ok {
			var s string
			if json.Unmarshal(v, &s) != nil || s == "" {
				return nil, fmt.Errorf("invalid toolbox %s", k)
			}
			stringsArg[k] = s
		}
	}
	if strings.TrimSpace(target) == "" && (action != "search" || stringsArg["server"] == "") {
		return nil, fmt.Errorf("toolbox %s needs a target", action)
	}
	// An opaque location refers to the menu originally shown to the model.
	// A name refers to the inventory when the call is made.
	refresh := action == "open" && !advertisedSkillLocation(target, skills) && !filepath.IsAbs(target) && (stringsArg["kind"] == "" || stringsArg["kind"] == "skill")
	if skills == nil || refresh {
		var release func()
		skills, _, release = w.DiscoverSkillsPinned()
		defer release()
	}
	if action == "search" {
		if !w.AllowsAgentTool("capability_search") {
			return nil, errors.New("agent profile does not allow toolbox search")
		}
		limit := 5
		if v, ok := args["limit"]; ok && (json.Unmarshal(v, &limit) != nil || limit < 1 || limit > 20) {
			return nil, errors.New("toolbox limit must be a whole number from 1 to 20")
		}
		if strings.Trim(target, " \t\r\n") == "" {
			target = ""
		}
		if len(target) > 4096 {
			return nil, errors.New("toolbox search is too long")
		}
		if stringsArg["cursor"] != "" && stringsArg["server"] == "" {
			return nil, errors.New("toolbox cursor requires a server")
		}
		return &Action{Call: call, workspace: w, Target: w.Root, Routine: true, lookup: &toolboxSearch{query: target, limit: limit, server: stringsArg["server"], cursor: stringsArg["cursor"], skills: skills}}, nil
	}
	if action == "run" {
		if target == "toolbox" {
			return nil, errors.New("toolbox cannot run toolbox")
		}
		if movableTool(target) {
			return nil, errors.New("toolbox run arguments must be an object")
		}
		return nil, model.ToolNotInToolbox(target)
	}
	if kind := stringsArg["kind"]; kind != "" && kind != "skill" && kind != "tool" && kind != "mcp_server" {
		return nil, fmt.Errorf("no %s named %q in the toolbox menu", kind, target)
	}
	if strings.HasPrefix(target, "skill:") {
		var err error
		target, err = canonicalSkillLocation(target, skills)
		if err != nil {
			return nil, err
		}
	}
	var matches []Skill
	for i := range skills {
		s := &skills[i]
		dir := filepath.Dir(s.Path)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(w.Root, dir)
		}
		if s.Name == target || target == dir || target == s.modelLocation() {
			matches = append(matches, *s)
		}
	}
	kind := stringsArg["kind"]
	if kind == "mcp_server" || ((len(matches) == 0 || kind == "tool") && kind != "skill" && w.MCP != nil && (w.MCP.HasServer(target) || strings.HasPrefix(target, "mcp_"))) {
		if !w.AllowsAgentTool("mcp_select_tool") {
			return nil, errors.New("agent profile does not allow opening MCP tools")
		}
		if w.MCP == nil || kind == "mcp_server" && !w.MCP.HasServer(target) {
			return nil, fmt.Errorf("unknown MCP server %q", target)
		}
		if args["resource"] != nil || args["offset"] != nil {
			return nil, errors.New("resource and offset apply to skill files")
		}
		if !w.MCP.HasServer(target) && w.MCP.HiddenTool != nil && w.MCP.HiddenTool(target) {
			subject := "Nothing"
			if kind == "tool" {
				subject = "No tool"
			}
			return nil, fmt.Errorf("%s named %s is in the toolbox menu. Use toolbox search to find it.", subject, model.ContextScalar(target))
		}
		return &Action{Call: call, Target: target, Routine: true, workspace: w, mcpOpen: target}, nil
	}
	if kind := stringsArg["kind"]; kind == "tool" || (kind == "" && len(matches) == 0) {
		_, behind := w.ToolCatalog()
		for _, tool := range behind {
			if target == tool.Name {
				if args["resource"] != nil || args["offset"] != nil {
					return nil, errors.New("resource and offset can only open skill files")
				}
				body, err := json.Marshal(map[string]any{"name": tool.Name, "description": tool.Description, "parameters": tool.Parameters})
				if err != nil {
					return nil, err
				}
				return &Action{Call: call, workspace: w, Routine: true, Target: w.Root, definition: string(body) + "\nRun it with toolbox run and arguments matching this schema."}, nil
			}
		}
		if kind == "tool" {
			return nil, fmt.Errorf("no tool named %q in the toolbox menu", target)
		}
	}
	if !w.AllowsAgentTool("skill") {
		return nil, errors.New("agent profile does not allow opening skills")
	}
	inner := map[string]any{}
	switch len(matches) {
	case 0:
		// Named reads can find a skill installed earlier in this turn.
		inner["name"] = target
	case 1:
		inner["location"] = matches[0].modelLocation()
		if _, chunk := w.ContextLimits[skillChunk]; chunk || args["offset"] != nil {
			inner["name"] = matches[0].Name
		}
	default:
		summary := matches[0].discoveryNotice
		budget := w.MaxToolResultBytes
		if summary != "" {
			budget -= min(budget, uint64(len(discoveryMarker)))
		}
		err := ambiguousSkillError(target, matches, budget)
		if summary != "" {
			_, err = w.attachSkillWarning(summary, w.MaxToolResultBytes, "", err)
		}
		return nil, err
	}
	if v := args["offset"]; v != nil {
		inner["offset"] = v
	}
	if v := stringsArg["resource"]; v != "" {
		inner["resource"] = v
	}
	raw, err := json.Marshal(inner)
	if err != nil {
		return nil, err
	}
	a, err := w.prepareSkill(model.Call{Name: "skill", Arguments: string(raw)}, skills)
	if err == nil {
		a.Call = call
	}
	return a, err
}

var searchWord = regexp.MustCompile(`[a-z0-9]+`)

func termCounts(text string) (map[string]int, int) {
	words := searchWord.FindAllString(strings.ToLower(text), -1)
	freq := map[string]int{}
	for _, word := range words {
		freq[word]++
	}
	return freq, len(words)
}

type skillHit struct {
	skill Skill
	path  string
}

func (q *toolboxSearch) ranked(root string) []skillHit {
	if q.server != "" {
		return nil
	}
	var docs []retrieval.Document
	var hits []skillHit
	seen := map[[2]string]bool{}
	for _, s := range q.skills {
		key := [2]string{s.Name, s.Description}
		if seen[key] {
			continue
		}
		seen[key] = true
		path := filepath.Dir(s.Path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		docs = append(docs, retrieval.Document{Key: path, Identities: []string{s.Name}, Primary: []string{s.Name}, Secondary: []string{s.Description}})
		hits = append(hits, skillHit{skill: s, path: path})
	}
	var ranked []skillHit
	for _, pos := range retrieval.Rank(q.query, docs, false) {
		ranked = append(ranked, hits[pos])
	}
	return ranked
}

type builtinMatch struct {
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	Arguments     map[string]any `json:"arguments"`
	exact         bool
	strong, total int
}

func (q *toolboxSearch) builtins(w *Workspace) []builtinMatch {
	if q.server != "" {
		return nil
	}
	_, behind := w.ToolCatalog()
	query := strings.ToLower(q.query)
	terms, _ := termCounts(query)
	var matches []builtinMatch
	for _, tool := range behind {
		words, _ := termCounts(tool.Name)
		description := strings.ToLower(tool.Description)
		m := builtinMatch{Name: tool.Name, Description: tool.Description, Arguments: tool.Parameters, exact: retrieval.ContainsIdentity(query, tool.Name)}
		for term := range terms {
			if words[term] > 0 {
				m.strong++
				m.total++
			} else if strings.Contains(description, term) {
				m.total++
			}
		}
		if m.exact || m.total > 0 {
			matches = append(matches, m)
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.exact != b.exact {
			return a.exact
		}
		if a.total != b.total {
			return a.total > b.total
		}
		return a.strong > b.strong
	})
	return matches
}

func (q *toolboxSearch) output(w *Workspace) (string, error) {
	hits := q.ranked(w.Root)
	type row struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Location    string `json:"location"`
	}
	rows := []row{}
	descLimit, _ := w.ContextLimits.Resolve(skillDescription, 1024)
	for _, h := range hits[:min(q.limit, len(hits))] {
		desc := h.skill.Description
		if len(desc) > descLimit {
			end := descLimit
			for end > 0 && !utf8.RuneStart(desc[end]) {
				end--
			}
			desc = desc[:end]
		}
		rows = append(rows, row{h.skill.Name, desc, h.path})
	}
	tools := q.builtins(w)
	var remote []mcp.Match
	var catalog mcp.SearchResult
	if w.MCP != nil {
		var err error
		catalog, err = w.MCP.Search(q.query, q.server)
		if err != nil {
			return "", err
		}
		remote = catalog.Matches
	}
	remoteTotal := len(remote)
	start := 0
	if q.cursor != "" && catalog.CursorPrefix != "" {
		value, ok := strings.CutPrefix(q.cursor, catalog.CursorPrefix)
		pos, err := strconv.Atoi(value)
		if !ok || err != nil || pos < 0 || pos > remoteTotal {
			return "", errors.New("invalid MCP search cursor")
		}
		start = pos
	}
	remote = remote[start:min(start+q.limit, remoteTotal)]
	outputCap := int(min(w.MaxToolResultBytes, 16<<10))
	matches := remote
	var page mcp.SearchPage
	if w.MCP != nil && catalog.State == "" && catalog.Authentication == nil {
		domainCap := outputCap
		if q.server == "" && domainCap > 512 {
			domainCap = (domainCap - 512) / 2
		}
		var err error
		page, err = w.MCP.SearchPage(remote, remoteTotal, start, catalog.CursorPrefix, domainCap)
		if err != nil {
			return "", err
		}
		remote = page.Tools
	}
	allTools := len(tools)
	for {
		counts := map[string]int{"skills": len(rows), "mcp_tools": 0}
		totals := map[string]int{"skills": len(hits), "mcp_tools": 0}
		result := map[string]any{"skills": rows, "mcp_tools": []any{}, "counts": counts, "total_matches": totals, "mcp_state": "unavailable"}
		if w.MCP != nil {
			delete(result, "mcp_state")
			counts["mcp_tools"] = len(remote)
			totals["mcp_tools"] = remoteTotal
			if len(remote) > 0 {
				result["mcp_tools"] = remote
			}
			if len(catalog.Unavailable) > 0 {
				result["mcp_unavailable"] = catalog.Unavailable
			}
			if catalog.Failure != "" {
				result["mcp_error"] = catalog.Failure
			}
			if catalog.Authentication != nil {
				result["authentication_required"] = catalog.Authentication
			} else if catalog.State != "" {
				result["mcp_state"] = catalog.State
			} else if len(hits)+remoteTotal+allTools == 0 {
				result["state"] = "no_match"
			}
			if page.NextCursor != nil && q.server != "" {
				result["next_cursor"] = *page.NextCursor
			}
			if page.ContextLimit != nil {
				result["mcp_context_limit"] = page.ContextLimit
			}
		}
		if allTools > 0 {
			counts["tools"] = len(tools)
			totals["tools"] = allTools
			result["tools"] = tools
		}
		body, err := json.Marshal(result)
		if err != nil {
			return "", err
		}
		if len(body) <= outputCap {
			if w.MCP != nil {
				page.Report(matches, w.MCP.Notice)
			}
			return string(body), nil
		}
		if len(tools) > 0 {
			tools = tools[:len(tools)-1]
			continue
		}
		if len(rows) == 0 {
			return "", errors.New("capability search result exceeds the tool result limit")
		}
		rows = rows[:len(rows)-1]
	}
}
