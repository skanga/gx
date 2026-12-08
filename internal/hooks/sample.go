// Package hooks runs command hooks and interprets their event responses.
package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"gx/internal/gateway"
	"gx/internal/profile"
)

type Notice struct {
	Kind string `json:"kind"`
	ID   string `json:"hook_id"`
	Text string `json:"text"`
}

func (n Notice) DisplayLine() string {
	if n.Kind == "message" {
		return gateway.SafeLine("Hook " + n.ID + ": " + n.Text)
	}
	return gateway.SafeLine("Hook " + n.Text)
}

type Outcome struct {
	Kind         string   `json:"kind"`
	Event        string   `json:"event"`
	Ran          int      `json:"ran"`
	Decision     string   `json:"decision"`
	Reason       *string  `json:"reason"`
	DecidedBy    *string  `json:"decided_by"`
	UpdatedInput any      `json:"updated_input"`
	Context      *string  `json:"additional_context"`
	Continue     *string  `json:"continue_reason"`
	Stop         *string  `json:"stop_reason"`
	Output       *string  `json:"updated_output"`
	Retry        bool     `json:"retry"`
	Notices      []Notice `json:"notices"`
	Refused      bool     `json:"trust_refused"`
	Skipped      int      `json:"skipped_waiting"`
}

var aliases = map[string][]string{"shell": {"Bash"}, "read_file": {"Read"}, "write_file": {"Write"}, "edit_file": {"Edit", "MultiEdit"}, "glob_files": {"Glob"}, "grep_files": {"Grep"}, "web_fetch": {"WebFetch"}, "web_search": {"WebSearch"}, "subagent": {"Task", "Agent"}, "ask_user_question": {"AskUserQuestion"}, "skill": {"Skill"}}

func matches(h profile.Hook, event, match string) bool {
	if h.Event != event {
		return false
	}
	if h.Matches(match) {
		return true
	}
	switch event {
	case "PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest", "PermissionDenied":
		for _, alias := range aliases[match] {
			if h.Matches(alias) {
				return true
			}
		}
	}
	return false
}

type Event struct {
	Activation                                            profile.HookActivation
	Name, Match, Surface, SessionID, TranscriptPath, Mode string
	Carried, HasMatch                                     bool
	Fields                                                map[string]any
}

func Dispatch(ctx context.Context, root, cwd string, ev Event, sample bool) (Outcome, error) {
	event, match := ev.Name, ev.Match
	result := Outcome{Kind: "hook_test", Event: event, Decision: "proceed", Notices: []Notice{}}
	if !sample {
		enabled, err := ev.Activation.Enabled(root)
		if !enabled || err != nil {
			return result, err
		}
	}
	list, err := ev.Activation.Load(root, cwd)
	if err != nil {
		return result, err
	}
	if list.Refused {
		result.Refused = true
		return result, nil
	}
	payload := map[string]any{"session_id": nil, "transcript_path": nil, "cwd": list.Workspace, "permission_mode": ev.Mode, "hook_event_name": event, "fx_surface": ev.Surface}
	if ev.SessionID != "" {
		payload["session_id"] = ev.SessionID
	}
	if ev.TranscriptPath != "" {
		payload["transcript_path"] = ev.TranscriptPath
	}
	for k, v := range ev.Fields {
		payload[k] = v
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	for _, saved := range list.Hooks {
		if !matches(saved, event, match) {
			continue
		}
		current, err := ev.Activation.Load(root, cwd)
		if err != nil {
			return result, err
		}
		if current.Refused {
			result.Refused = true
			break
		}
		if !sample && !current.Enabled {
			break
		}
		idx := slices.IndexFunc(current.Hooks, func(h profile.Hook) bool { return h.File == saved.File && h.ID == saved.ID })
		if idx < 0 {
			continue
		}
		h := current.Hooks[idx]
		if !matches(h, event, match) || h.Status == "disabled" {
			continue
		}
		if (!sample || os.Getenv("AI_AGENT") == "gx") && h.Status != "trusted" {
			if h.Status == "waiting" {
				result.Skipped++
			} else if h.Status == "changed" {
				result.Notices = append(result.Notices, Notice{"changed", h.ID, h.ID + ": its hook file changed since you trusted this folder. Run gx hook trust to review it."})
				if canDeny(event) {
					reason := "hook " + h.ID + " changed since you trusted this folder. Run gx hook trust to review it."
					result.vote(h.ID, "deny", &reason)
				}
			}
			continue
		}
		out, diag, err := run(ctx, h, list.Workspace, ev.SessionID, raw)
		if ctx.Err() != nil {
			result.Ran++
			recordRun(root, ev, result, true)
			return result, ctx.Err()
		}
		result.Ran++
		result.apply(h, strings.TrimSpace(out), diag, err, ev.Carried)
	}
	if result.Decision == "deny" {
		result.UpdatedInput = nil
	}
	if result.Decision == "proceed" && result.Continue != nil {
		result.Decision = "continue"
	}
	recordRun(root, ev, result, false)
	return result, nil
}
func canDeny(event string) bool {
	switch event {
	case "PreToolUse", "PermissionRequest", "UserPromptSubmit", "InstructionsLoaded", "PreCompact", "ConfigChange", "PreModelSwitch":
		return true
	}
	return false
}
func (r *Outcome) vote(id, decision string, reason *string) {
	order := []string{"proceed", "allow", "ask", "deny"}
	if slices.Index(order, decision) > slices.Index(order, r.Decision) {
		r.Decision = decision
		r.DecidedBy = &id
		r.Reason = reason
	}
}
func (r *Outcome) addContext(id, text string) {
	chars := []rune(text)
	if len(chars) > 10000 {
		text = string(chars[:10000])
		r.Notices = append(r.Notices, Notice{"cut", id, id + ": the added context was cut to 10000 characters"})
	}
	if r.Context != nil {
		text = *r.Context + "\n\n" + text
	}
	r.Context = &text
}
func (r *Outcome) fail(h profile.Hook, detail string) {
	r.Notices = append(r.Notices, Notice{"failure", h.ID, h.ID + " failed: " + detail})
	if h.OnFailure == "block" && canDeny(r.Event) {
		reason := h.ID + " failed and is set to block on failure: " + detail
		r.vote(h.ID, "deny", &reason)
	}
}
func (r *Outcome) apply(h profile.Hook, out, diag string, runErr error, carried bool) {
	var exit *exec.ExitError
	if errors.As(runErr, &exit) && exit.ExitCode() == 2 {
		switch {
		case canDeny(r.Event):
			if diag == "" {
				diag = "blocked by a hook"
			}
			r.vote(h.ID, "deny", &diag)
		case r.Event == "Stop" || r.Event == "SubagentStop":
			if diag == "" {
				diag = "A Stop hook asked gx to keep going."
			}
			if r.Continue == nil {
				r.Continue = &diag
			}
		case r.Event == "PostToolBatch":
			if diag == "" {
				diag = "A hook stopped the turn."
			}
			if r.Stop == nil {
				r.Stop = &diag
			}
		case r.Event == "PostToolUse" || r.Event == "PostToolUseFailure":
			if diag != "" {
				r.addContext(h.ID, diag)
			}
		default:
			if diag != "" {
				r.Notices = append(r.Notices, Notice{"message", h.ID, diag})
			}
		}
		return
	}
	object := strings.HasPrefix(out, "{") && strings.HasSuffix(out, "}")
	if runErr != nil && (!object || h.OnFailure == "block") {
		detail := "could not start: " + runErr.Error()
		if errors.As(runErr, &exit) {
			detail = fmt.Sprintf("exited with code %d", exit.ExitCode())
		}
		if errors.Is(runErr, context.DeadlineExceeded) {
			detail = "timed out"
		}
		if diag != "" {
			line, _, _ := strings.Cut(diag, "\n")
			detail += ": " + line
		}
		r.fail(h, detail)
		return
	}
	if !object {
		switch r.Event {
		case "UserPromptSubmit", "SessionStart", "PostModelSwitch", "PreCompact":
			if out != "" {
				r.addContext(h.ID, out)
			}
		}
		return
	}
	var a struct {
		Decision                          string
		Reason, SystemMessage, StopReason *string
		Continue                          *bool
		HookSpecificOutput                struct {
			HookEventName, PermissionDecision                          string
			PermissionDecisionReason, AdditionalContext, UpdatedPrompt *string
			UpdatedInput, UpdatedToolOutput, UpdatedMCPToolOutput      json.RawMessage
			Retry                                                      bool
			Decision                                                   struct {
				Behavior string
				Message  *string
			}
		}
	}
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		r.fail(h, "returned output gx could not read: stdout is not valid JSON")
		return
	}
	v := a.HookSpecificOutput
	if v.HookEventName != "" && v.HookEventName != r.Event {
		r.fail(h, "hookEventName does not match "+r.Event)
		return
	}
	if r.Event == "PreToolUse" && len(v.UpdatedInput) > 0 {
		maxDepth := 256
		if carried {
			maxDepth--
		}
		if v.UpdatedInput[0] != '{' {
			r.fail(h, "returned output gx could not read: updatedInput must be an object")
			return
		}
		if ExceedsInputDepth(string(v.UpdatedInput), maxDepth) {
			r.fail(h, "returned output gx could not read: updatedInput nests too deeply")
			return
		}
	}
	decision, reason := "proceed", a.Reason
	switch a.Decision {
	case "block":
		switch r.Event {
		case "Stop", "SubagentStop":
			if r.Continue == nil {
				r.Continue = reason
				if r.Continue == nil {
					r.Continue = strptr("A Stop hook asked gx to keep going.")
				}
			}
		case "PostToolUse", "PostToolUseFailure":
			if reason != nil {
				r.addContext(h.ID, *reason)
			}
		case "PostToolBatch":
			if r.Stop == nil {
				r.Stop = reason
				if r.Stop == nil {
					r.Stop = strptr("A hook stopped the turn.")
				}
			}
		case "PermissionRequest":
		default:
			decision = "deny"
		}
	case "approve":
		decision = "allow"
	}
	if (r.Event == "PreToolUse" || r.Event == "PreModelSwitch") && v.PermissionDecision != "" {
		switch v.PermissionDecision {
		case "allow", "ask", "deny":
			decision = v.PermissionDecision
		case "defer":
			decision = "proceed"
		default:
			r.fail(h, "invalid permissionDecision")
			return
		}
		if v.PermissionDecisionReason != nil {
			reason = v.PermissionDecisionReason
		}
	}
	if r.Event == "PermissionRequest" {
		decision = "proceed"
		if v.Decision.Behavior == "allow" || v.Decision.Behavior == "deny" {
			decision, reason = v.Decision.Behavior, v.Decision.Message
		}
	}
	if decision != "proceed" {
		allowed := decision == "deny" && canDeny(r.Event) || (decision == "allow" || decision == "ask") && (r.Event == "PreToolUse" || r.Event == "PermissionRequest" && decision == "allow")
		if allowed {
			r.vote(h.ID, decision, reason)
		} else {
			r.Notices = append(r.Notices, Notice{"dropped", h.ID, fmt.Sprintf("%s returned %s, which %s does not accept", h.ID, decision, r.Event)})
		}
	}
	if a.SystemMessage != nil {
		r.Notices = append(r.Notices, Notice{"message", h.ID, *a.SystemMessage})
	}
	if a.Continue != nil && !*a.Continue && r.Stop == nil {
		switch r.Event {
		case "PreToolUse", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "PostToolBatch":
			r.Stop = a.StopReason
			if r.Stop == nil {
				r.Stop = strptr("A hook stopped the turn.")
			}
		}
	}
	if v.AdditionalContext != nil {
		switch r.Event {
		case "Stop", "SubagentStop":
			if r.Continue == nil {
				r.Continue = v.AdditionalContext
			}
		case "PreToolUse", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "PostToolBatch", "SubagentStart", "SessionStart", "PostModelSwitch", "PreCompact":
			r.addContext(h.ID, *v.AdditionalContext)
		}
	}
	if r.UpdatedInput == nil {
		if r.Event == "PreToolUse" && len(v.UpdatedInput) > 0 {
			r.UpdatedInput = v.UpdatedInput
		} else if r.Event == "UserPromptSubmit" && v.UpdatedPrompt != nil {
			r.UpdatedInput = *v.UpdatedPrompt
		}
	}
	if r.Event == "PermissionDenied" {
		r.Retry = r.Retry || v.Retry
	}
	if r.Event == "PostToolUse" && r.Output == nil {
		value := v.UpdatedToolOutput
		if value == nil {
			value = v.UpdatedMCPToolOutput
		}
		if value != nil {
			var text string
			if value[0] != '"' || json.Unmarshal(value, &text) != nil {
				text = string(value)
			}
			r.Output = &text
		}
	}
}
func strptr(s string) *string { return &s }

// ExceedsInputDepth counts JSON containers outside quoted strings.
func ExceedsInputDepth(input string, limit int) bool {
	depth := 0
	quoted, escaped := false, false
	for _, r := range input {
		if quoted {
			if escaped {
				escaped = false
			} else if r == '\\' {
				escaped = true
			} else if r == '"' {
				quoted = false
			}
			continue
		}
		switch r {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			if depth > limit {
				return true
			}
		case '}', ']':
			depth--
		}
	}
	return false
}
