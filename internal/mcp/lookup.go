package mcp

import (
	"gx/internal/model"

	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var decodeScalar = func() *strings.Replacer {
	pairs := []string{"&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", "\""}
	for r := rune(0); r < 32; r++ {
		pairs = append(pairs, model.ContextScalar(string(r)), string(r))
	}
	for _, r := range []rune{127, 0x85, 0x2028, 0x2029} {
		pairs = append(pairs, model.ContextScalar(string(r)), string(r))
	}
	return strings.NewReplacer(pairs...)
}()

// inline renders one terminal line, cutting only between characters or escapes.
func inline(text string, budget int) string {
	var out strings.Builder
	space := false
	last := 0
	for _, r := range text {
		if strings.ContainsRune(" \r\n\t\v\f", r) {
			space = out.Len() > 0
			continue
		}
		part := string(r)
		switch {
		case r < 32 || r == 127:
			part = fmt.Sprintf("\\x%02x", r)
		case r >= 0x80 && r <= 0x9f, r >= 0x200b && r <= 0x200f, r >= 0x2028 && r <= 0x202e, r >= 0x2060 && r <= 0x206f, r == 0xfeff:
			part = fmt.Sprintf("\\u{%04x}", r)
		}
		if space {
			part = " " + part
			space = false
		}
		if out.Len()+len(part) > budget {
			return out.String()[:last] + strings.Repeat(".", min(3, budget))
		}
		out.WriteString(part)
		if out.Len() <= budget-3 {
			last = out.Len()
		}
	}
	return out.String()
}

// Lookup uses the foreground agent's catalog and permission filter.
func (r *Runtime) Lookup(verb, target string) (string, error) {
	if target == "" || len(target) > 4096 {
		return "", errors.New("invalid MCP lookup target")
	}
	if verb == "help" {
		unavailable := fmt.Errorf("No MCP tool named %s is available to this agent.", inline(target, 256))
		if r.hidden(target) {
			return "", unavailable
		}
		s, err := r.owner(target)
		if err != nil {
			return "", unavailable
		}
		if err = r.load(s); err != nil {
			if why := r.loginGuidance(s, err); why != "" {
				return "", errors.New(why)
			}
			why := s.environmentProblem()
			if why == "" {
				why = s.failureMessage(err)
			}
			return "", errors.New(inline(why, 1024))
		}
		m, ok := r.aliases[target]
		if !ok {
			return "", unavailable
		}
		m = r.Selected(m)
		if _, err = r.selectedSchema(m); err != nil {
			return "", err
		}
		return lookupHelp(m), nil
	}
	query, server := target, ""
	limit := 20
	switch verb {
	case "list":
		query, server = "", target
		limit = 2000
	case "search":
	default:
		return "", errors.New("unknown MCP lookup")
	}
	result, err := r.Search(query, server)
	if err != nil {
		return "", err
	}
	var problem string
	switch {
	case result.State == "server_not_found":
		problem = "No MCP server by that name is available to this agent."
	case result.Authentication != nil && result.Authentication.Interactive:
		problem = result.Authentication.Message
	case result.Authentication != nil:
		problem = fmt.Sprintf("MCP server '%s' needs %s set before gx starts.", result.Authentication.Server, result.Authentication.Environment)
	case result.Failure != "":
		problem = result.Failure
	case len(result.Unavailable) > 0:
		problem = strings.Join(result.Unavailable, " ")
	}
	if problem != "" {
		return "", errors.New(inline(decodeScalar.Replace(problem), 1024))
	}
	var out strings.Builder
	for _, m := range result.Matches[:min(len(result.Matches), limit)] {
		row := r.searchRow(m)
		fmt.Fprintf(&out, "%s\t%s\n", inline(row.Name, 256), inline(decodeScalar.Replace(row.Description), 160))
	}
	return out.String(), nil
}

var plainKey = regexp.MustCompile("^[A-Za-z0-9_$-]+$")

func lookupKey(key string) string {
	if plainKey.MatchString(key) {
		return key
	}
	return strconv.Quote(inline(key, 128))
}

type lookupSchema struct {
	Type               json.RawMessage
	Properties         json.RawMessage
	Items              json.RawMessage
	Enum, AnyOf, OneOf []json.RawMessage
	Const              json.RawMessage
	Required           []string
	Description        string
}

func lookupLiteral(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return "any"
	}
	return inline(b.String(), 40)
}

func argName(s lookupSchema, k string) string {
	name := lookupKey(k)
	if !slices.Contains(s.Required, k) {
		name += "?"
	}
	return name
}

func lookupType(raw json.RawMessage, depth int) string {
	var s lookupSchema
	if json.Unmarshal(raw, &s) != nil {
		return "any"
	}
	if s.Const != nil {
		return lookupLiteral(s.Const)
	}
	for i, choices := range [][]json.RawMessage{s.Enum, s.AnyOf, s.OneOf} {
		if len(choices) == 0 {
			continue
		}
		var parts []string
		for _, c := range choices[:min(12, len(choices))] {
			if i == 0 {
				parts = append(parts, lookupLiteral(c))
			} else {
				parts = append(parts, lookupType(c, depth+1))
			}
		}
		if len(choices) > 12 {
			parts = append(parts, "…")
		}
		return strings.Join(parts, " | ")
	}
	var names []string
	var name string
	if json.Unmarshal(s.Type, &name) == nil && name != "" {
		names = []string{name}
	} else {
		json.Unmarshal(s.Type, &names)
	}
	if len(names) == 0 {
		switch {
		case s.Properties != nil:
			names = []string{"object"}
		case s.Items != nil:
			names = []string{"array"}
		default:
			return "any"
		}
	}
	var parts []string
	for i, name := range names[:min(12, len(names))] {
		if slices.Contains(names[:i], name) {
			continue
		}
		switch name {
		case "string", "integer", "number", "boolean", "null":
		case "array":
			t := "any"
			if depth < 3 && s.Items != nil {
				t = lookupType(s.Items, depth+1)
				if len(t) > 512 {
					t = "any"
				}
			}
			if strings.Contains(t, " | ") {
				t = "(" + t + ")"
			}
			name = t + "[]"
		case "object":
			if depth < 3 {
				props, _ := members(s.Properties)
				var fields []string
				for _, p := range props[:min(12, len(props))] {
					fields = append(fields, argName(s, p.name)+": "+lookupType(p.raw, depth+1))
				}
				if len(props) > 12 {
					fields = append(fields, "…")
				}
				if len(fields) > 0 {
					name = "{" + strings.Join(fields, ", ") + "}"
				}
			}
		default:
			name = "any"
		}
		parts = append(parts, name)
	}
	if len(names) > 12 {
		parts = append(parts, "…")
	}
	return strings.Join(parts, " | ")
}

func lookupHelp(m Match) string {
	var out strings.Builder
	fmt.Fprintln(&out, inline(m.Name, 256))
	desc := strings.Trim(decodeScalar.Replace(m.Description), " \r\n\v\f\t")
	budget := 2000
	if desc != "" {
		for _, line := range strings.Split(desc, "\n") {
			if budget <= 0 {
				out.WriteString("...\n")
				break
			}
			text := inline(line, budget)
			fmt.Fprintln(&out, text)
			budget -= len(text) + 1
		}
	}
	var schema lookupSchema
	json.Unmarshal(m.Arguments, &schema)
	props, _ := members(schema.Properties)
	if len(props) == 0 {
		return out.String() + "\nArguments: none; pass {} or nothing.\n"
	}
	out.WriteString("\nArguments, as one JSON object:\n")
	var labels, descriptions []string
	width := 0
	for _, p := range props[:min(64, len(props))] {
		var arg lookupSchema
		json.Unmarshal(p.raw, &arg)
		label := argName(schema, p.name) + ": " + lookupType(p.raw, 0)
		width = max(width, len(label))
		labels = append(labels, label)
		descriptions = append(descriptions, inline(arg.Description, 200))
	}
	for i, label := range labels {
		fmt.Fprintf(&out, "  %s", label)
		if descriptions[i] != "" {
			out.WriteString(strings.Repeat(" ", max(0, min(width, 40)-len(label))+2))
			out.WriteString(descriptions[i])
		}
		out.WriteByte('\n')
	}
	if len(props) > 64 {
		fmt.Fprintf(&out, "  … and %d more\n", len(props)-64)
	}
	return out.String()
}
