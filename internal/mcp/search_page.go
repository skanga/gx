package mcp

import (
	"gx/internal/model"

	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type SearchLimitReport struct {
	Name      string `json:"name"`
	Action    string `json:"action"`
	Omitted   *int   `json:"omitted_count,omitempty"`
	Observed  int    `json:"observed_bytes"`
	Effective int    `json:"effective_bytes"`
	Source    string `json:"source"`
	Override  string `json:"override"`
}

type SearchPage struct {
	Tools        []Match            `json:"tools"`
	Count        int                `json:"count"`
	Total        int                `json:"total_matches"`
	More         bool               `json:"more_available"`
	NextCursor   *string            `json:"next_cursor"`
	ContextLimit *SearchLimitReport `json:"context_limit,omitempty"`
}

func (p *SearchPage) measure(start int, prefix string) (int, error) {
	p.Count = len(p.Tools)
	p.More = start+p.Count < p.Total
	p.NextCursor = nil
	if p.More && prefix != "" {
		cursor := prefix + strconv.Itoa(start+p.Count)
		p.NextCursor = &cursor
	}
	data, err := encodeSearchPage(*p)
	return len(data), err
}

func encodeSearchPage(p SearchPage) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

func usageTags(server, tool string) []string {
	tags := []string{"mcp"}
	for _, name := range []string{server, tool} {
		words := strings.FieldsFunc(name, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-')
		})
		for _, word := range words {
			word = strings.ToLower(word)
			if !slices.Contains(tags, word) {
				tags = append(tags, word)
				if len(tags) == 16 {
					return tags
				}
			}
		}
	}
	return tags
}

func (r *Runtime) searchRow(m Match) Match {
	limit, source := r.limit("mcp_description_bytes", 1024)
	m.Usage = usageTags(m.Server, m.wireName)
	text := model.ContextScalar(m.fullDescription)
	m.Description = utf8Prefix(text, limit)
	if len(text) > limit {
		if i := strings.LastIndexByte(m.Description, '&'); i >= 0 && !strings.Contains(m.Description[i:], ";") {
			m.Description = m.Description[:i]
		}
		m.ContextLimit = &SearchLimitReport{Name: "mcp_description_bytes", Action: "truncated", Observed: len(text), Effective: limit, Source: source, Override: "--context-limit mcp_description_bytes=BYTES|off"}
	}
	schemaLimit, _ := r.limit("mcp_selected_schema_bytes", 64<<10)
	if len(m.Arguments) > schemaLimit {
		m.Arguments = nil
		m.OpenForArguments = true
	}
	return m
}

// SearchPage fits the MCP portion before the toolbox combines it with other results.
func (r *Runtime) SearchPage(matches []Match, total, start int, prefix string, capBytes int) (SearchPage, error) {
	p := SearchPage{Tools: make([]Match, len(matches)), Total: total}
	for i, m := range matches {
		p.Tools[i] = r.searchRow(m)
	}
	limit, source := r.limit("mcp_search_result_bytes", 16<<10)
	limit = min(limit, capBytes)
	size, err := p.measure(start, prefix)
	full := slices.Clone(p.Tools)
	for i := len(p.Tools) - 1; err == nil && size > limit && i >= 0; i-- {
		if p.Tools[i].Arguments == nil {
			continue
		}
		p.Tools[i].Arguments = nil
		p.Tools[i].OpenForArguments = true
		size, err = p.measure(start, prefix)
	}
	if err != nil || size <= limit {
		return p, err
	}
	omitted := 0
	p.ContextLimit = &SearchLimitReport{Name: "mcp_search_result_bytes", Action: "omitted", Omitted: &omitted, Observed: size, Effective: limit, Source: source, Override: "--context-limit mcp_search_result_bytes=BYTES|off"}
	for size > limit && len(p.Tools) > 0 {
		p.Tools = p.Tools[:len(p.Tools)-1]
		omitted++
		size, err = p.measure(start, prefix)
		if err != nil {
			return p, err
		}
	}
	for i := range p.Tools {
		if full[i].Arguments == nil {
			continue
		}
		stripped := p.Tools[i]
		p.Tools[i] = full[i]
		size, err = p.measure(start, prefix)
		if err != nil {
			return p, err
		}
		if size > limit {
			p.Tools[i] = stripped
			break
		}
	}
	return p, nil
}

// Report describes only the rows that actually reach the model.
func (p SearchPage) Report(matches []Match, notice func(string)) {
	if notice == nil {
		return
	}
	for _, m := range p.Tools {
		if lim := m.ContextLimit; lim != nil {
			notice(fmt.Sprintf("[context] MCP description for %q truncated: observed=%d bytes effective=%d bytes source=%s; override with %s", m.Name, lim.Observed, lim.Effective, lim.Source, lim.Override))
		}
	}
	if lim := p.ContextLimit; lim != nil {
		var names []string
		for _, m := range matches[len(p.Tools):] {
			names = append(names, m.Name)
		}
		notice(fmt.Sprintf("[context] MCP search omitted %d tool(s) (%s): observed=%d bytes effective=%d bytes source=%s; override with %s", len(names), strings.Join(names, ", "), lim.Observed, lim.Effective, lim.Source, lim.Override))
	}
}
