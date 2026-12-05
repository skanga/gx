package model

import (
	"context"
	"errors"
	"fmt"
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
	if m.Role != "assistant" {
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

// JoinedReply includes text continued across cuts, until a user or tool interrupted it.
func JoinedReply(messages []Message, end int) string {
	start := end
	for start > 0 {
		m := messages[start-1]
		if m.Role != "assistant" || m.OutputCut == nil || m.OutputCut.Skipped > 0 || len(m.Calls) > 0 {
			break
		}
		start--
	}
	var b strings.Builder
	for _, m := range messages[start : end+1] {
		b.WriteString(m.Content)
	}
	return b.String()
}
