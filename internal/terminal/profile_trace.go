package terminal

import (
	"strconv"
	"strings"

	"gx/internal/profile"
)

func (t *Terminal) traceProfile(p profile.AgentProfile) {
	trace := t.frameTrace
	if trace.Out == nil {
		return
	}
	source, mod := p.Source, p.ModName
	if p.FX != nil {
		source, mod = p.FX.Source, p.FX.Mod
	}
	if source == "" {
		source = "session"
		if p.Name == "main" || p.Name == "agent" {
			source = "builtin"
		}
	}
	for _, key := range p.IgnoredKeys {
		reason := "unknown_key"
		if key == "permission_mode" {
			reason = source + "_cannot_set_permissions"
		}
		// Project keys can contain newlines and terminal escape sequences.
		safe := strconv.Quote(key)
		trace.Line("profile", "event=profile_key_ignored name=%s key=%s reason=%s", p.Name, safe[1:len(safe)-1], reason)
	}
	prompt := "gx"
	if p.Prompt != "" {
		prompt = "append"
		if p.Replace {
			prompt = "replace"
		}
	}
	tools := "*"
	if p.Tools != nil && t.Agent.Workspace != nil {
		w := *t.Agent.Workspace
		w.AgentTools = p.Tools
		direct, _ := w.ToolCatalog()
		names := make([]string, 0, len(direct))
		for _, tool := range direct {
			names = append(names, tool.Name)
		}
		tools = strings.Join(names, ",")
	}
	trace.Line("profile", "event=profile_resolved agent=main name=%s source=%s mod=%s prompt=%s tools=%s", p.Name, source, mod, prompt, tools)
	trace.Line("profile", "event=profile_mode agent=main name=%s parent=%s mode=%s", p.Name, traceMode(t.Agent.Mode), traceMode(t.Agent.PermissionMode()))
}

func traceMode(mode string) string {
	if mode == "full-access" {
		return "yolo"
	}
	return mode
}
