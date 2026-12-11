package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gx/internal/model"
	"gx/internal/profile"
)

// ToolPlacement holds explicit overrides. Only install_skill is in toolbox by default.
type ToolPlacement map[string]bool

func (p *ToolPlacement) Set(raw string) error {
	name, value, ok := strings.Cut(raw, "=")
	name = strings.Trim(name, " \t\r\n")
	value = strings.ToLower(strings.Trim(value, " \t\r\n"))
	if !ok || name == "" || value == "" {
		return errors.New("--tool-placement takes <tool>=toolbox or <tool>=direct")
	}
	if !profile.IsMovableTool(name) {
		return errors.New("--tool-placement names a built-in tool that can move: " + strings.Join(profile.MovableTools(), ", "))
	}
	if value != "direct" && value != "toolbox" {
		return errors.New("--tool-placement puts a tool in toolbox or direct")
	}
	if *p == nil {
		*p = ToolPlacement{}
	}
	(*p)[profile.CanonicalToolName(name)] = value == "toolbox"
	return nil
}

func movableTool(name string) bool {
	return name == "subagent" || name == "monitor" || name == "web_search" || name == "vision" || name == "ask_user_question" || name == "read_tool_result" || slices.ContainsFunc(specs, func(s toolSpec) bool { return s.name == name })
}

func (p ToolPlacement) behind(name string) bool {
	if v, ok := p[profile.CanonicalToolName(name)]; ok {
		return v
	}
	return profile.DefaultPlacement(name) == "toolbox"
}

func (w *Workspace) AllowsAgentTool(name string) bool {
	rules := w.AgentTools
	if w.ToolRules.HidesBuiltin(name) {
		return false
	}
	name = profile.CanonicalToolName(name)
	if name == "monitor" && (w.Monitors == nil || !w.AllowsAgentTool("shell")) {
		return false
	}
	if rules.Allows(name) {
		return true
	}
	if slices.Contains(rules, "!"+name) {
		return false
	}
	switch name {
	case "skill", "mcp_select_tool", "capability_search":
		return rules.Allows("toolbox")
	case "toolbox":
		if w.SubagentTool != nil && w.Placement.behind("subagent") && w.AllowsAgentTool("subagent") {
			return true
		}
		if w.Placement.behind("monitor") && w.AllowsAgentTool("monitor") {
			return true
		}
		if w.Placement.behind("web_search") && w.AllowsAgentTool("web_search") {
			return true
		}
		if w.InspectImages != nil && w.Placement.behind("vision") && w.AllowsAgentTool("vision") {
			return true
		}
		for _, old := range []string{"skill", "mcp_select_tool", "capability_search"} {
			if rules.Allows(old) && !w.ToolRules.HidesBuiltin(old) {
				return true
			}
		}
		for _, spec := range Tools() {
			if w.Placement.behind(spec.Name) && !w.ToolRules.HidesBuiltin(spec.Name) && rules.Allows(profile.CanonicalToolName(spec.Name)) {
				return true
			}
		}
	}
	return false
}

var toolboxWebSearch = model.Tool{
	Name:        "web_search",
	Description: "Search the public web for information and sources.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query":           map[string]any{"type": "string", "minLength": 2},
			"allowed_domains": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"blocked_domains": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required":             []string{"query"},
		"additionalProperties": false,
	},
}

func (w *Workspace) ToolCatalog() (direct, behind []model.Tool) {
	definitions := tools(w.sandbox != nil || w.sandboxErr != nil)
	if w.SubagentTool != nil {
		definitions = append(definitions, *w.SubagentTool)
	}
	if w.Monitors != nil {
		definitions = append(definitions, monitorTool)
	}
	if w.Placement.behind("web_search") {
		definitions = append(definitions, toolboxWebSearch)
	}
	if w.InspectImages != nil {
		definitions = append(definitions, VisionTool)
	}
	for _, t := range definitions {
		if !w.AllowsAgentTool(t.Name) {
			continue
		}
		if w.Placement.behind(t.Name) {
			behind = append(behind, t)
		} else if t.Name != "list_files" && t.Name != "search" {
			// Older sessions can still invoke these aliases by name.
			direct = append(direct, t)
		}
	}
	return
}

// Keep the provider's toolbox call in history. All execution and permission
// checks use the carried operation, with the same provider call ID.
func CarriedTool(call model.Call) model.Call {
	if call.Name != "toolbox" || call.ArgumentError != "" {
		return call
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(call.Arguments), &fields) != nil {
		return call
	}
	var name string
	if json.Unmarshal(fields["run"], &name) != nil || (!movableTool(name) && !strings.HasPrefix(name, "mcp_")) {
		return call
	}
	for key := range fields {
		if key != "run" && key != "arguments" {
			return call
		}
	}
	raw, ok := fields["arguments"]
	if !ok {
		raw = json.RawMessage("{}")
	}
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return call
		}
		raw = []byte(s)
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return call
	}
	call.Name, call.Arguments = name, string(raw)
	return call
}
