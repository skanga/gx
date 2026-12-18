package model

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var ErrOutputLimit = errors.New("provider reached its output limit")

// OutputCut records the calls withheld from a length-limited provider reply.
type OutputCut struct {
	ProviderExecuted bool `json:",omitempty"`
	Skipped          int
	FirstTool        string `json:",omitempty"`
}

// OutputLimitNotice describes the recovery step for a truncated response.
func (m Message) OutputLimitNotice(lowEffort bool) string {
	suffix := "."
	if lowEffort {
		suffix = ", at low effort."
	}
	switch {
	case len(m.Calls) > 0:
		word := "calls"
		if len(m.Calls) == 1 {
			word = "call"
		}
		return fmt.Sprintf("The reply reached its output limit and was cut off. gx received %d complete tool %s and will continue in smaller steps.", len(m.Calls), word)
	case m.OutputCut.Skipped > 0:
		return "The reply reached its output limit before its tool call was complete. Asking the model to do it in smaller steps" + suffix
	case m.Content != "":
		return "The reply reached its output limit and was cut off. Asking the model to continue from where it stopped."
	default:
		return "The reply reached its output limit before any text or tool call. Asking the model to take a smaller step" + suffix
	}
}

func (m Message) OutputLimitStop(count int) string {
	prefix := "The reply reached its output limit"
	if count > 1 {
		prefix += fmt.Sprintf(" %d times in a row", count)
	}
	const next = " Continue with a follow-up prompt if needed."
	if m.OutputCut.ProviderExecuted {
		return prefix + " after a provider tool ran, so gx stopped the turn." + next
	}
	if len(m.Calls) > 0 || m.OutputCut.Skipped > 0 {
		return prefix + " before its tool calls were complete, so gx did not run them." + next
	}
	return prefix + " before it was complete, so gx stopped the turn." + next
}

func (m Message) CutNote() string {
	if len(m.Calls) > 0 {
		return fmt.Sprintf("Your reply reached its output limit. The %d complete tool call(s) have results above. The remaining calls did not run. Continue the work in smaller steps.", len(m.Calls))
	}
	if m.OutputCut.Skipped > 0 {
		return fmt.Sprintf("Your reply reached its output limit before its tool call %q was complete. It did not run. Continue the work in smaller steps.", m.OutputCut.FirstTool)
	}
	if m.Content != "" {
		return "Your reply reached its output limit. Continue from exactly where your text stopped, without repeating it."
	}
	return "Your last reply reached its output limit before any text or tool call, likely while thinking. Think less and take one small step now: one or two tool calls, or a short answer."
}

type OutputRecovery struct {
	Consecutive             int
	RaiseLimit, LowerEffort bool
}

func (r *OutputRecovery) Observe(m Message) {
	if m.Role == "user" {
		*r = OutputRecovery{}
		return
	}
	if m.Role != "assistant" && m.Role != StopContinuationRole {
		return
	}
	lowered := r.LowerEffort
	r.LowerEffort = false
	if m.OutputCut == nil {
		r.Consecutive = 0
		return
	}
	r.Consecutive++
	r.RaiseLimit = true
	r.LowerEffort = !lowered && len(m.Calls) == 0 && (m.OutputCut.Skipped > 0 || m.Content == "")
}

type outputRecoveryKey struct{}

func (r OutputRecovery) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, outputRecoveryKey{}, r)
}
func RecoveryFrom(ctx context.Context) OutputRecovery {
	r, _ := ctx.Value(outputRecoveryKey{}).(OutputRecovery)
	return r
}

// JoinedReply includes completed Stop-hook candidates and text continued across output cuts.
func JoinedReply(messages []Message, end int) string {
	var segments []string
	for i := end; i >= 0; {
		m := messages[i]
		if i != end && m.Role != StopContinuationRole {
			if m.Role == "user" || m.EndsTurn() {
				break
			}
			i--
			continue
		}
		start := i
		for start > 0 {
			prev := messages[start-1]
			if prev.Role != "assistant" || prev.OutputCut == nil || prev.OutputCut.Skipped > 0 || len(prev.Calls) > 0 {
				break
			}
			start--
		}
		content := m.Content
		if start < i {
			var segment strings.Builder
			for _, part := range messages[start : i+1] {
				segment.WriteString(part.Content)
			}
			content = segment.String()
		}
		if content != "" {
			segments = append(segments, content)
		}
		i = start - 1
	}
	slices.Reverse(segments)
	return strings.Join(segments, "\n")
}
