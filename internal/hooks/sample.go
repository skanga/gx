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
	"syscall"

	"gx/internal/gateway"
	"gx/internal/netdiag"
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
	contextCuts            []Notice
	continueHook, stopHook string
	Kind                   string   `json:"kind"`
	Event                  string   `json:"event"`
	Ran                    int      `json:"ran"`
	Decision               string   `json:"decision"`
	Reason                 *string  `json:"reason"`
	DecidedBy              *string  `json:"decided_by"`
	UpdatedInput           any      `json:"updated_input"`
	Context                *string  `json:"additional_context"`
	Continue               *string  `json:"continue_reason"`
	Stop                   *string  `json:"stop_reason"`
	Output                 *string  `json:"updated_output"`
	Retry                  bool     `json:"retry"`
	Notices                []Notice `json:"notices"`
	Refused                bool     `json:"trust_refused"`
	Skipped                int      `json:"skipped_waiting"`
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
		enabled, err := ev.Activation.Enabled(root, cwd)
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
		if ev.Surface == "subagent" {
			payload["agent_id"] = ev.SessionID
		}
	}
	if turn := netdiag.TurnID(ctx); turn != 0 {
		payload["fx_turn_id"] = turn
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
	trustRequired := !sample || os.Getenv("AI_AGENT") == "gx"
	for _, h := range list.Hooks {
		if h.Status == "disabled" || !matches(h, event, match) {
			continue
		}
		if trustRequired {
			if h.Status == "waiting" {
				result.Skipped++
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
			state := current.StatusOfSnapshotHook(h)
			if state == "changed" {
				result.Notices = append(result.Notices, Notice{"changed", h.ID, h.ID + ": its hook file changed since you trusted this folder. Run /trust or gx hook trust to review it."})
				if canDeny(event) {
					reason := "hook " + h.ID + " changed since you trusted this folder. Run /trust or gx hook trust to review it."
					result.vote(h.ID, "deny", &reason)
				}
			}
			if state != "trusted" {
				continue
			}
		}
		out, diag, err := run(ctx, h, list.Workspace, ev.SessionID, raw)
		if ctx.Err() != nil {
			result.Ran++
			recordRun(root, ev, result, true)
			return result, ctx.Err()
		}
		result.Ran++
		result.apply(h, strings.Trim(out, " \t\r\n"), diag, err, ev.Carried)
	}
	result.finish()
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
	text, cut := cutHookText(text, 10000)
	if cut {
		r.contextCuts = append(r.contextCuts, cutNotice(id, "added context"))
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
	if errors.Is(runErr, errHookOutputLimit) {
		r.fail(h, errHookOutputLimit.Error())
		return
	}
	if errors.Is(runErr, context.DeadlineExceeded) {
		r.fail(h, "timed out")
		return
	}
	if errors.As(runErr, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			detail := fmt.Sprintf("was stopped by signal %d", status.Signal())
			r.fail(h, withFirstLine(detail, diag))
			return
		}
	}
	missingScript := (r.Event == "Stop" || r.Event == "SubagentStop") && out == "" && (strings.Contains(diag, "No such file") || strings.Contains(diag, "Can't open"))
	if errors.As(runErr, &exit) && exit.ExitCode() == 2 && !missingScript {
		r.exitTwo(h.ID, diag)
		return
	}
	object := strings.HasPrefix(out, "{") && strings.HasSuffix(out, "}")
	var fields answerFields
	var parsed bool
	if object {
		fields, parsed = decodeAnswer(out)
	}
	if runErr != nil && (!parsed || h.OnFailure == "block" || !errors.As(runErr, &exit)) {
		detail, _ := cutHookText(runErr.Error(), 1000)
		if errors.As(runErr, &exit) {
			detail = withFirstLine(fmt.Sprintf("exited with code %d", exit.ExitCode()), diag)
		} else {
			detail = "could not start: " + detail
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
	if !parsed {
		r.fail(h, "returned output gx could not read: stdout is not valid JSON")
		return
	}
	answer, err := readAnswer(fields, r.Event, carried)
	if err != nil {
		detail, _ := cutHookText(err.Error(), 1000)
		r.fail(h, "returned output gx could not read: "+detail)
		return
	}
	r.mergeAnswer(h.ID, answer)
}

func withFirstLine(detail, diag string) string {
	if diag == "" {
		return detail
	}
	line, _, _ := strings.Cut(diag, "\n")
	line, _ = cutHookText(line, 1000)
	return detail + ": " + line
}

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
