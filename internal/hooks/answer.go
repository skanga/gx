package hooks

import (
	"encoding/json"
	"errors"
	"fmt"

	"gx/internal/jsonwire"
)

// A hook response can contribute several fields. Validate it in full before
// merging any of them into the event's outcome.
type hookAnswer struct {
	decision                                     string
	reason, message, context, more, stop, output *string
	input                                        any
	retry                                        bool
}

type answerFields map[string]json.RawMessage

func (f answerFields) text(key string) (*string, error) {
	raw, ok := f[key]
	if !ok {
		return nil, nil
	}
	var text string
	if raw[0] != '"' || json.Unmarshal(raw, &text) != nil {
		return nil, fmt.Errorf("%s must be a string", key)
	}
	return &text, nil
}
func (f answerFields) boolean(key string) (*bool, error) {
	raw, ok := f[key]
	if !ok {
		return nil, nil
	}
	switch string(raw) {
	case "true", "false":
		v := string(raw) == "true"
		return &v, nil
	}
	return nil, fmt.Errorf("%s must be a boolean", key)
}
func (f answerFields) object(key string) (answerFields, error) {
	raw, ok := f[key]
	if !ok {
		return nil, nil
	}
	var out answerFields
	if raw[0] != '{' || json.Unmarshal(raw, &out) != nil {
		return nil, fmt.Errorf("%s must be an object", key)
	}
	return out, nil
}

func valueOr(value *string, fallback string) *string {
	if value != nil {
		return value
	}
	return &fallback
}

func readAnswer(fields answerFields, event string, carried bool) (a hookAnswer, err error) {
	a.message, err = fields.text("systemMessage")
	if err != nil {
		return a, err
	}
	cont, err := fields.boolean("continue")
	if err != nil {
		return a, err
	}
	if cont != nil && !*cont && event != "Stop" && event != "SubagentStop" {
		reason, err := fields.text("stopReason")
		if err != nil {
			return a, err
		}
		a.stop = valueOr(reason, "A hook stopped the turn.")
	}
	decision, err := fields.text("decision")
	if err != nil {
		return a, err
	}
	if decision != nil {
		reason, err := fields.text("reason")
		if err != nil {
			return a, err
		}
		switch *decision {
		case "block":
			switch event {
			case "Stop", "SubagentStop":
				a.more = valueOr(reason, "A Stop hook asked gx to keep going.")
			case "PostToolUse", "PostToolUseFailure":
				a.context = reason
			case "PostToolBatch":
				a.stop = valueOr(reason, "A hook stopped the turn.")
			case "PermissionRequest":
			default:
				a.decision, a.reason = "deny", reason
			}
		case "approve":
			if event != "PermissionRequest" {
				a.decision, a.reason = "allow", reason
			}
		}
	}
	inner, err := fields.object("hookSpecificOutput")
	if err != nil || inner == nil {
		return a, err
	}
	name, err := inner.text("hookEventName")
	if err != nil {
		return a, err
	}
	if name != nil && *name != event {
		return a, fmt.Errorf("hookEventName is \"%s\", not \"%s\"", *name, event)
	}
	if event == "PreToolUse" || event == "PreModelSwitch" {
		decision, err := inner.text("permissionDecision")
		if err != nil {
			return a, err
		}
		if decision != nil {
			switch *decision {
			case "allow", "ask", "deny":
				a.decision = *decision
			case "defer":
				a.decision = ""
			default:
				return a, errors.New("permissionDecision must be allow, deny, ask, or defer")
			}
		}
		reason, err := inner.text("permissionDecisionReason")
		if err != nil {
			return a, err
		}
		if reason != nil {
			a.reason = reason
		}
	}
	if event == "PreToolUse" {
		if raw := inner["updatedInput"]; raw != nil {
			if raw[0] != '{' {
				return a, errors.New("updatedInput must be an object")
			}
			depth := 256
			if carried {
				depth--
			}
			if ExceedsInputDepth(string(raw), depth) {
				return a, errors.New("updatedInput nests too deeply")
			}
			a.input = json.RawMessage(renderHookValue(raw))
		}
	}
	switch event {
	case "PermissionRequest":
		d, err := inner.object("decision")
		if err != nil {
			return a, err
		}
		if d != nil {
			b, err := d.text("behavior")
			if err != nil || b == nil || (*b != "allow" && *b != "deny") {
				return a, errors.New("decision.behavior must be allow or deny")
			}
			a.decision = *b
			m, err := d.text("message")
			if err != nil {
				return a, errors.New("decision.message must be a string")
			}
			a.reason = m
		}
	case "PermissionDenied":
		b, err := inner.boolean("retry")
		if err != nil {
			return a, err
		}
		a.retry = b != nil && *b
	case "Stop", "SubagentStop":
		if a.more == nil {
			a.more, err = inner.text("additionalContext")
			if err != nil {
				return a, err
			}
		}
	case "PreToolUse", "PostToolUse", "UserPromptSubmit", "PostToolUseFailure", "PostToolBatch", "SubagentStart", "PostModelSwitch", "SessionStart", "PreCompact":
		context, err := inner.text("additionalContext")
		if err != nil {
			return a, err
		}
		if context != nil {
			a.context = context
		}
	}
	if event == "UserPromptSubmit" {
		prompt, err := inner.text("updatedPrompt")
		if err != nil {
			return a, err
		}
		if prompt != nil {
			a.input = *prompt
		}
	}
	if event == "PostToolUse" {
		raw := inner["updatedToolOutput"]
		if raw == nil {
			raw = inner["updatedMCPToolOutput"]
		}
		if raw != nil {
			var text string
			if raw[0] == '"' {
				if err := json.Unmarshal(raw, &text); err != nil {
					return a, err
				}
			} else {
				if ExceedsInputDepth(string(raw), 256) {
					return a, errors.New("updatedToolOutput nests too deeply")
				}
				text = renderHookValue(raw)
			}
			a.output = &text
		}
	}
	return a, nil
}

func cutHookText(text string, limit int) (string, bool) {
	for i := range text {
		if limit == 0 {
			return text[:i], true
		}
		limit--
	}
	return text, false
}

func cutNotice(id, field string) Notice {
	return Notice{"cut", id, id + ": the " + field + " was cut to 10000 characters"}
}

func (r *Outcome) mergeAnswer(id string, a hookAnswer) {
	if d := a.decision; d != "" {
		allowed := d == "deny" && canDeny(r.Event) || d == "allow" && (r.Event == "PreToolUse" || r.Event == "PermissionRequest") || d == "ask" && r.Event == "PreToolUse"
		if allowed {
			r.vote(id, d, a.reason)
		} else {
			r.Notices = append(r.Notices, Notice{"dropped", id, fmt.Sprintf("%s returned %s, which %s does not accept", id, d, r.Event)})
		}
	}
	if a.stop != nil {
		switch r.Event {
		case "PreToolUse", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "PostToolBatch":
			if r.Stop == nil {
				r.Stop = a.stop
				r.stopHook = id
			}
		default:
			r.Notices = append(r.Notices, Notice{"dropped", id, fmt.Sprintf("%s returned a stop request, which %s does not accept", id, r.Event)})
		}
	}
	if a.message != nil {
		text, cut := cutHookText(*a.message, 10000)
		r.Notices = append(r.Notices, Notice{"message", id, text})
		if cut {
			r.Notices = append(r.Notices, cutNotice(id, "message"))
		}
	}
	if a.context != nil {
		r.addContext(id, *a.context)
	}
	if r.Continue == nil && a.more != nil {
		r.Continue = a.more
		r.continueHook = id
	}
	if r.UpdatedInput == nil {
		r.UpdatedInput = a.input
	}
	if r.Output == nil {
		r.Output = a.output
	}
	r.Retry = r.Retry || a.retry
}

func (r *Outcome) finish() {
	if r.Decision == "deny" {
		r.UpdatedInput = nil
	}
	if r.Decision == "proceed" && r.Continue != nil {
		r.Decision = "continue"
	}
	if r.Reason != nil && r.DecidedBy != nil {
		r.cutField(&r.Reason, *r.DecidedBy, "reason")
	}
	r.Notices = append(r.Notices, r.contextCuts...)
	r.contextCuts = nil
	r.cutField(&r.Continue, r.continueHook, "continue text")
	r.cutField(&r.Stop, r.stopHook, "stop reason")
}
func (r *Outcome) cutField(value **string, id, field string) {
	if *value == nil {
		return
	}
	if text, cut := cutHookText(**value, 10000); cut {
		*value = &text
		r.Notices = append(r.Notices, cutNotice(id, field))
	}
}

func decodeAnswer(out string) (answerFields, bool) {
	if !jsonwire.Valid([]byte(out)) || !jsonwire.ValidWithinDepth(out, 10000) {
		return nil, false
	}
	var fields answerFields
	if json.Unmarshal([]byte(out), &fields) != nil {
		return nil, false
	}
	return fields, true
}

func (r *Outcome) exitTwo(id, diag string) {
	var a hookAnswer
	var detail *string
	if diag != "" {
		detail = &diag
	}
	switch {
	case canDeny(r.Event):
		a.decision = "deny"
		a.reason = valueOr(detail, "blocked by a hook")
	case r.Event == "Stop" || r.Event == "SubagentStop":
		a.more = valueOr(detail, "A Stop hook asked gx to keep going.")
	case r.Event == "PostToolBatch":
		a.stop = valueOr(detail, "A hook stopped the turn.")
	case r.Event == "PostToolUse" || r.Event == "PostToolUseFailure":
		a.context = detail
	default:
		a.message = detail
	}
	r.mergeAnswer(id, a)
}
