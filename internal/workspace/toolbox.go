package workspace

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/mcp"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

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
	if skills == nil {
		skills = w.SkillCatalog()
	}
	if action == "search" {
		if !w.AllowsAgentTool("capability_search") {
			return nil, errors.New("agent profile does not allow toolbox search")
		}
		limit := 5
		if v, ok := args["limit"]; ok && (json.Unmarshal(v, &limit) != nil || limit < 1 || limit > 20) {
			return nil, errors.New("toolbox limit must be a whole number from 1 to 20")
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
		return nil, fmt.Errorf("no tool named %q in toolbox", target)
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
		var paths []string
		for _, s := range matches {
			paths = append(paths, s.modelLocation())
		}
		return nil, fmt.Errorf("ambiguous skill name %q; select one of %s", target, strings.Join(paths, ", "))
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
	skill                         Skill
	name, description             map[string]int
	nameLen, descLen, primaryHits int
	exact                         bool
	score                         float64
	path                          string
}

func bm25(tf, length int, average float64) float64 {
	return float64(tf) * 2.2 / (float64(tf) + 1.2*(0.25+0.75*float64(length)/average))
}

func (q *toolboxSearch) ranked(root string) []skillHit {
	if q.server != "" {
		return nil
	}
	var docs []skillHit
	seen := map[[2]string]bool{}
	query := strings.ToLower(q.query)
	terms := searchWord.FindAllString(query, -1)
	sort.Strings(terms)
	terms = slices.Compact(terms)
	df := map[string]int{}
	var totalName, totalDesc int
	for _, s := range q.skills {
		key := [2]string{s.Name, s.Description}
		if seen[key] {
			continue
		}
		seen[key] = true
		n, nl := termCounts(s.Name)
		d, dl := termCounts(s.Description)
		for _, term := range terms {
			if n[term]+d[term] > 0 {
				df[term]++
			}
		}
		totalName += nl
		totalDesc += dl
		path := filepath.Dir(s.Path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		docs = append(docs, skillHit{skill: s, name: n, description: d, nameLen: nl, descLen: dl, path: path})
	}
	count := float64(len(docs))
	if count == 0 {
		return nil
	}
	avgN, avgD := max(1, float64(totalName)/count), max(1, float64(totalDesc)/count)
	hits := make([]skillHit, 0)
	for _, doc := range docs {
		name := strings.ToLower(doc.skill.Name)
		doc.exact = wholeIdentity(query, name)
		secondary := 0
		for _, term := range terms {
			n, d := doc.name[term], doc.description[term]
			if n > 0 {
				doc.primaryHits++
			}
			if d > 0 && ((len(term) >= 4 && df[term] < len(docs)) || (len(term) < 4 && df[term] <= len(docs)/32)) {
				secondary++
			}
			idf := math.Log1p((count - float64(df[term]) + 0.5) / (float64(df[term]) + 0.5))
			doc.score += idf * (3*bm25(n, doc.nameLen, avgN) + bm25(d, doc.descLen, avgD))
		}
		if doc.exact || len(terms) == 1 && doc.primaryHits > 0 || doc.primaryHits+secondary >= 2 {
			hits = append(hits, doc)
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.exact != b.exact {
			return a.exact
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if a.primaryHits != b.primaryHits {
			return a.primaryHits > b.primaryHits
		}
		return strings.ToLower(a.path) < strings.ToLower(b.path)
	})
	return hits
}
func wholeIdentity(query, name string) bool {
	if name == "" {
		return false
	}
	ident := func(b byte) bool { return alphanumeric(b) || b == '_' || b == '-' }
	for pos := 0; pos < len(query); {
		i := strings.Index(query[pos:], name)
		if i < 0 {
			return false
		}
		i += pos
		end := i + len(name)
		if (i == 0 || !ident(query[i-1])) && (end == len(query) || !ident(query[end])) {
			return true
		}
		pos = i + 1
	}
	return false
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
		m := builtinMatch{Name: tool.Name, Description: tool.Description, Arguments: tool.Parameters, exact: wholeIdentity(query, tool.Name)}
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
	descLimit, _ := w.ContextLimits.resolve(skillDescription, 1024)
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
	var unavailable []string
	if w.MCP != nil {
		var err error
		remote, unavailable, err = w.MCP.Search(q.query, q.server)
		if err != nil {
			return "", err
		}
	}
	remoteTotal := len(remote)
	start := 0
	var cursorPrefix string
	if q.server != "" {
		hash := sha256.New()
		fmt.Fprintf(hash, "%s\x00%s\x00", q.server, q.query)
		for _, m := range remote {
			fmt.Fprintf(hash, "%s\x00", m.Name)
		}
		cursorPrefix = fmt.Sprintf("m:%x:", hash.Sum(nil)[:8])
		if q.cursor != "" {
			pos, err := strconv.Atoi(strings.TrimPrefix(q.cursor, cursorPrefix))
			if !strings.HasPrefix(q.cursor, cursorPrefix) || err != nil || pos < 1 || pos >= remoteTotal {
				return "", errors.New("invalid MCP search cursor")
			}
			start = pos
		}
	}
	remote = remote[start:min(start+q.limit, remoteTotal)]
	previews := make([]string, len(remote))
	for i, m := range remote {
		previews[i] = m.Description
		remote[i] = w.MCP.SearchRow(m)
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
			if len(unavailable) > 0 {
				result["mcp_unavailable"] = unavailable
			}
			if len(hits)+remoteTotal+allTools == 0 {
				result["state"] = "no_match"
			}
			if q.server != "" && len(remote) > 0 && start+len(remote) < remoteTotal {
				result["next_cursor"] = cursorPrefix + strconv.Itoa(start+len(remote))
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
		if uint64(len(body)) <= min(w.MaxToolResultBytes, 16<<10) {
			return string(body), nil
		}
		if len(tools) > 0 {
			tools = tools[:len(tools)-1]
			continue
		}
		if len(remote) > 0 {
			removed := false
			for i := len(remote) - 1; i >= 0; i-- {
				if remote[i].Arguments != nil {
					remote[i].Arguments = nil
					remote[i].OpenForArguments = true
					remote[i].Description = previews[i]
					removed = true
					break
				}
			}
			if !removed {
				remote = remote[:len(remote)-1]
			}
			continue
		}
		if len(rows) == 0 {
			return "", errors.New("capability search result exceeds the tool result limit")
		}
		rows = rows[:len(rows)-1]
	}
}
