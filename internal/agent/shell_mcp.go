package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"gx/internal/mcp"
	"gx/internal/mcpbridge"
	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/workspace"
)

// The parent shell owns the operation in the transcript. Its model call ID
// supplies the review context. Only the command's stdout/stderr becomes shell output.
func (a *Agent) shellMCP(ctx context.Context, w *workspace.Workspace, parent string, turn *permissions.Turn, name, args string) mcpbridge.Reply {
	if err := mcp.ValidateCommandArguments(args); err != nil {
		return mcpbridge.Reply{Code: 2, Text: err.Error()}
	}
	mode := a.PermissionMode()
	rules, err := a.permissionRules(w, mode)
	if err != nil {
		return mcpbridge.Reply{Code: 5, Text: "Cannot read configured permission rules: " + err.Error()}
	}
	decision := rules.Decision(name, name)
	if decision == "deny" || slices.Contains(w.AgentTools, "!"+name) || (!w.AllowsAgentTool("toolbox") && !w.AllowsAgentTool(name)) {
		return mcpbridge.Reply{Code: 5, Text: name + " did not run. Tool access was denied by configured policy."}
	}
	if err := w.MCP.ResolveCommandTool(name); err != nil {
		return mcpbridge.Reply{Code: 1, Text: err.Error()}
	}
	action, err := w.Prepare(ctx, model.Call{ID: parent, Name: name, Arguments: args})
	if err != nil {
		return mcpbridge.Reply{Code: 1, Text: err.Error()}
	}
	allowed, reason, err := a.authorize(ctx, mode, decision, "", "", action, turn, true)
	if err != nil || !allowed {
		if err != nil {
			reason = err.Error()
		} else {
			reason = permissions.DenialSummary(reason)
		}
		return mcpbridge.Reply{Code: 5, Text: fmt.Sprintf("%s did not run. %s", name, reason)}
	}
	if err := ctx.Err(); err != nil {
		return mcpbridge.Reply{Code: 1, Text: err.Error()}
	}
	if a.PermissionMode() != mode {
		return mcpbridge.Reply{Code: 5, Text: modeChangedDuringReview}
	}
	if report := a.MCPProgress; report != nil {
		ctx = mcp.WithProgress(ctx, func(text string) { report(parent, text) })
	}
	data, err := action.ExecuteMCPCommand(mcp.WithToolCallID(ctx, parent))
	var busy workspace.MCPRoomTimeout
	if errors.As(err, &busy) {
		return mcpbridge.Reply{Code: 4, Text: busy.Error()}
	}
	if errors.Is(err, mcp.ErrCommandTool) {
		return mcpbridge.Reply{Code: 6, Text: name + " returned an error:\n" + data}
	}
	if err != nil {
		return mcpbridge.Reply{Code: 1, Text: err.Error()}
	}
	return mcpbridge.Reply{Text: data}
}
