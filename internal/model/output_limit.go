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
	Skipped   int
	FirstTool string `json:",omitempty"`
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
	return "Your reply reached its output limit before producing text or a tool call. Take a smaller step now."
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
