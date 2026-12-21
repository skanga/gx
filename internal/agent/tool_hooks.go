package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"gx/internal/hooks"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

// All pre-tool notes precede post-tool notes, followed by the batch note.
type toolHooks struct {
	rerun               bool
	capture             *turnCapture
	agent               *Agent
	preNotes, postNotes []string
	carried             bool
	stop                *string
}

func (h *toolHooks) dispatch(ctx context.Context, event string, call model.Call, fields map[string]any) (hooks.Outcome, error) {
	a := h.agent
	if a.Profile == "" {
		return hooks.Outcome{}, nil
	}
	if fields == nil {
		fields = make(map[string]any)
	}
	input := json.RawMessage(call.Arguments)
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	if !json.Valid(input) {
		return hooks.Outcome{}, nil
	}
	fields["tool_name"], fields["tool_input"], fields["tool_use_id"] = call.Name, input, call.ID
	outcome, err := a.dispatchHook(ctx, event, call.Name, h.carried, fields)
	if outcome.Context != nil {
		note := fmt.Sprintf("<hook-context event=%q tool=%q>\n%s\n</hook-context>", event, call.Name, *outcome.Context)
		if event != "PreToolUse" {
			h.postNotes = append(h.postNotes, note)
		} else if outcome.Decision != "deny" && outcome.Stop == nil {
			h.preNotes = append(h.preNotes, note)
		}
	}
	if outcome.Stop != nil && h.stop == nil {
		h.stop = outcome.Stop
	}
	return outcome, err
}

func (a *Agent) dispatchHook(ctx context.Context, event, match string, carried bool, fields map[string]any) (hooks.Outcome, error) {
	outcome, err := hooks.Dispatch(ctx, a.Profile, a.Workspace.LaunchDirectory, hooks.Event{Activation: a.HookActivation, Name: event, Match: match, Surface: a.HookSurface, Carried: carried, SessionID: a.Session.ID(), TranscriptPath: a.Session.TranscriptPath(), Mode: a.PermissionMode(), Fields: fields}, false)
	a.showHookNotices(outcome)
	return outcome, err
}

func (a *Agent) showHookNotices(outcome hooks.Outcome) {
	for _, n := range outcome.Notices {
		level := "warning"
		if n.Kind == "message" {
			level = "info"
		}
		a.notifyHook(level, n.Text)
	}
}

func (h *toolHooks) finishBatch(ctx context.Context, calls []model.Call) error {
	if len(calls) == 0 || h.agent.Profile == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	type batchCall struct {
		Name  string          `json:"tool_name"`
		ID    string          `json:"tool_use_id"`
		Input json.RawMessage `json:"tool_input"`
	}
	batch := make([]batchCall, len(calls))
	for i, call := range calls {
		input := strings.TrimSpace(call.Arguments)
		if call.ArgumentError != "" || !strings.HasPrefix(input, "{") || !json.Valid([]byte(input)) {
			input = "{}"
		}
		batch[i] = batchCall{call.Name, call.ID, json.RawMessage(input)}
	}
	outcome, err := h.agent.dispatchHook(ctx, "PostToolBatch", "", false, map[string]any{"tool_calls": batch})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		h.agent.notifyHook("warning", err.Error())
	}
	if h.stop == nil {
		h.stop = outcome.Stop
	}
	if outcome.Context != nil {
		h.postNotes = append(h.postNotes, "<hook-context event=\"PostToolBatch\">\n"+*outcome.Context+"\n</hook-context>")
	}
	return h.agent.Session.AppendHookContext(append(h.preNotes, h.postNotes...))
}

var ErrPromptBlocked = errors.New("prompt blocked by hook")

func (a *Agent) submitPrompt(ctx context.Context, prompt string) (string, string, error) {
	if a.Profile == "" || a.HookSurface == "subagent" {
		return prompt, "", nil
	}
	outcome, err := a.dispatchHook(ctx, "UserPromptSubmit", "", false, map[string]any{"prompt": prompt})
	// A completed submit hook still admits the prompt on an explicit editor cancel.
	// Persist it so a first turn cancelled before inference remains resumable.
	if ctx.Err() != nil && (err != nil || !errors.Is(context.Cause(ctx), ErrEditorPromptCancelled)) {
		return "", "", ctx.Err()
	}
	if err != nil {
		a.notifyHook("warning", err.Error())
		return prompt, "", nil
	}
	if outcome.Decision == "deny" || outcome.Stop != nil {
		prefix, reason := "A hook blocked this prompt: ", outcome.Stop
		if outcome.Decision == "deny" {
			reason = outcome.Reason
			for _, n := range outcome.Notices {
				if n.Kind == "changed" && outcome.DecidedBy != nil && n.ID == *outcome.DecidedBy {
					prefix = "Prompt stopped: "
					break
				}
			}
		}
		detail := "no reason given"
		if reason != nil {
			detail = *reason
		}
		a.notifyHook("warning", prefix+detail)
		return "", "", ErrPromptBlocked
	}
	if updated, ok := outcome.UpdatedInput.(string); ok {
		prompt = updated
	}
	if outcome.Context == nil {
		return prompt, "", nil
	}
	return prompt, "<hook-context event=\"UserPromptSubmit\">\n" + *outcome.Context + "\n</hook-context>", nil
}

// Model-request hooks observe the request without changing its result.
func (a *Agent) observeHook(ctx context.Context, event string, fields map[string]any) {
	if _, err := a.dispatchHook(ctx, event, "", false, fields); err != nil && ctx.Err() == nil {
		a.notifyHook("warning", err.Error())
	}
}

func (a *Agent) stopFailure(ctx context.Context, err error) {
	status := http.StatusBadGateway
	var response interface{ HTTPStatus() int }
	var retry *model.RetryFailure
	switch {
	case errors.As(err, &response):
		status = response.HTTPStatus()
	case errors.Is(err, model.ErrContextOverflow):
		status = http.StatusRequestEntityTooLarge
	case errors.As(err, &retry) && retry.Cause == "rate_limited":
		status = http.StatusTooManyRequests
	case errors.As(err, &retry) && retry.Cause == "server":
		status = http.StatusInternalServerError
	}
	a.observeHook(ctx, "StopFailure", map[string]any{"status": status, "error": model.RedactDiagnostic(err.Error())})
}

// A completed reply and its continuation are saved as one message so recovery
// cannot end a turn between the hook's decision and the next request.
func (a *Agent) checkStopHook(ctx context.Context, reply *model.Message, continuations int) error {
	if a.Profile == "" || continuations >= 3 {
		return nil
	}
	event := "Stop"
	if a.HookSurface == "subagent" {
		event = "SubagentStop"
	}
	outcome, err := a.dispatchHook(ctx, event, "", false, map[string]any{
		"last_assistant_message": reply.Content, "stop_hook_active": continuations > 0,
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		a.notifyHook("warning", err.Error())
		return nil
	}
	if outcome.Continue != nil {
		reply.Role = model.StopContinuationRole
		reply.ContextNote = fmt.Sprintf("<hook-context event=%q>\n%s\n</hook-context>", event, *outcome.Continue)
	}
	return nil
}

func visionRecord(v model.VisionResult) session.ToolResultRecord {
	r := session.ToolResultRecord{Text: v.Content, Usage: v.Usage, DisplayError: v.FailureDetail}
	if v.ProviderUnavailable {
		r.ContextNote = model.VisionOutageNotice
	}
	return r
}

func (h *toolHooks) finish(ctx context.Context, call model.Call, status string, record session.ToolResultRecord) (string, error) {
	if ctx.Err() == nil && status != "cancelled" && h.agent.Profile != "" {
		event := "PostToolUse"
		fields := map[string]any{}
		if status == "completed" {
			fields["tool_response"] = record.Text
			if raw := json.RawMessage(record.Text); json.Valid(raw) {
				fields["tool_response"] = raw
			}
		} else {
			event = "PostToolUseFailure"
			fields["error"], fields["is_interrupt"] = record.Text, false
		}
		outcome, err := h.dispatch(ctx, event, call, fields)
		if err != nil && ctx.Err() == nil {
			h.agent.notifyHook("warning", err.Error())
		}
		if outcome.Output != nil {
			record.Text = h.replacement(call.Name, *outcome.Output)
			record.DisplayError, record.ImageHandle = "", ""
			record.FullFileView, record.Images = false, nil
		}
	}
	display := record.Text
	if record.DisplayError != "" {
		display = record.DisplayError
	}
	err := h.agent.Session.FinishTool(call.ID, status, record)
	if err == nil {
		err = h.agent.journalToolResult(call, status, record)
	}
	if err == nil && h.agent.Observer != nil {
		h.agent.Observer.ToolResult(call, status, record.ModelOutput(status))
	}
	return display, err
}

func (h *toolHooks) replacement(name, text string) string {
	limit := h.agent.Workspace.MaxToolResultBytes
	if limit == 0 {
		limit = profile.DefaultToolBytes
	}
	if uint64(len(text)) <= limit {
		return text
	}
	marker := fmt.Sprintf("\n... [tool result truncated for %s: original %d bytes; cap is %d bytes]\n", name, len(text), limit)
	end := max(0, int(limit)-len(marker))
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	h.agent.notifyHook("info", fmt.Sprintf("Hook output for %s was cut to %d bytes, the tool result limit", name, limit))
	if len(marker) > int(limit) {
		return marker[:limit]
	}
	return text[:end] + marker
}

// fx finalizes an explicitly interrupted turn before observing the event. Its
// finalization scope uses the default ask mode and has no transcript path.
func (a *Agent) interruptHook(ctx context.Context, turnID uint64) {
	outcome, _ := hooks.Dispatch(ctx, a.Profile, a.Workspace.LaunchDirectory, hooks.Event{Activation: a.HookActivation,
		Name: "Interrupt", Surface: a.HookSurface, SessionID: a.Session.ID(), Mode: "ask",
		Fields: map[string]any{"fx_turn_id": turnID},
	}, false)
	a.showHookNotices(outcome)
}
