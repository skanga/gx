package session

import (
	"context"
	"slices"

	"gx/internal/model"
)

// ReviewResult carries the recorded operation identity. Output cannot claim
// to be a permission decision or a user's answer by copying its JSON.
type ReviewResult struct {
	ID, Tool, Content string
	Answered          bool
}

func (s *Session) PermissionReviewContext(ctx context.Context, callID string) (request string, results []ReviewResult, olderOmitted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := s.state.Messages
	start := len(messages) - 1
	for start >= 0 && messages[start].Role != "user" {
		if ctx.Err() != nil {
			return "", nil, false
		}
		start--
	}
	if start < 0 {
		return "", nil, false
	}
	// Report turns and child approval notices have a user role for scheduling.
	// Only a human-authored prompt supplies the reviewer's request.
	for i := start; i >= 0; i-- {
		if ctx.Err() != nil {
			return "", nil, false
		}
		if messages[i].IsHumanPrompt() {
			request = messages[i].Content
			break
		}
	}
	if callID == "" {
		return request, nil, false
	}
	turn := messages[start+1:]
	boundary := -1
	for i := len(turn) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return "", nil, false
		}
		if turn[i].Role == "assistant" && slices.ContainsFunc(turn[i].Calls, func(c model.Call) bool { return c.ID == callID }) {
			boundary = i
			break
		}
	}
	if boundary < 0 {
		return request, nil, false
	}
	// Tool results and operations are appended in the same order. Walk
	// backward so long-lived sessions only visit their relevant suffix.
	ops := s.state.Operations
	opIndex := len(ops) - 1
	for i := boundary - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return "", nil, false
		}
		m := turn[i]
		if m.Role != "tool" || m.ToolCallID == "" || m.ReviewFeedback {
			continue
		}
		r := ReviewResult{ID: m.ToolCallID, Tool: "unknown", Content: m.Content}
		match := opIndex
		for match >= 0 && ops[match].Call.ID != m.ToolCallID {
			if ctx.Err() != nil {
				return "", nil, false
			}
			match--
		}
		if match >= 0 {
			op := ops[match]
			opIndex = match - 1
			if op.Status == "denied" {
				continue
			}
			r.Tool = op.Call.Name
			r.Answered = op.Status == "completed" && r.Tool == "ask_user_question"
		}
		if len(results) == 16 {
			olderOmitted = true
			break
		}
		results = append(results, r)
	}
	slices.Reverse(results)
	return request, results, olderOmitted
}

// ChildMailTurn distinguishes a new turn started by a report from mail
// folded into an existing human or delegated turn.
func (s *Session) ChildMailTurn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		if m := &s.state.Messages[i]; m.Role == "user" {
			return m.ChildMail
		}
	}
	return false
}

// ReviewHistory keeps approval amendments separate from human requests.
// They count against the context budget but never authorize another action.
type ReviewHistory struct {
	Requests                      []string
	Omitted                       int
	PastFeedback, CurrentFeedback []string
}

// A checkpoint's summary belongs to the model and cannot supply user intent.
func (s *Session) RootReviewHistory(ctx context.Context) ReviewHistory {
	return s.reviewHistory(ctx, false)
}

// DirectChildReviewHistory uses only the current human request on this
// child's screen. A later message from another agent ends that authority.
func (s *Session) DirectChildReviewHistory(ctx context.Context) ReviewHistory {
	return s.reviewHistory(ctx, true)
}

func (s *Session) reviewHistory(ctx context.Context, directChild bool) (h ReviewHistory) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := 0
	if n := len(s.state.Checkpoints); n > 0 {
		c := s.state.Checkpoints[n-1]
		cut = min(c.End, len(s.state.Messages))
		if c.WithinTurn {
			for i := cut - 1; i >= 0; i-- {
				if ctx.Err() != nil {
					return ReviewHistory{}
				}
				if s.state.Messages[i].Role == "user" {
					cut = i
					break
				}
			}
		}
		for _, turn := range s.state.TurnSeals {
			if ctx.Err() != nil {
				return ReviewHistory{}
			}
			if turn.End <= cut {
				h.Omitted++
			}
		}
		h.Omitted = max(1, h.Omitted)
	}
	sealed := 0
	if n := len(s.state.TurnSeals); n > 0 {
		sealed = s.state.TurnSeals[n-1].End
	}
	for i := range s.state.Messages {
		if ctx.Err() != nil {
			return ReviewHistory{}
		}
		m := &s.state.Messages[i]
		if m.Role == "steering" && m.ApprovalFeedbackFor != "" && !m.ChildMail && m.Content != "" {
			if i < sealed {
				h.PastFeedback = append(h.PastFeedback, m.Content)
			} else {
				h.CurrentFeedback = append(h.CurrentFeedback, m.Content)
			}
		}
		if directChild && m.Role == "user" {
			h.Requests = nil
		}
		if i >= cut && m.IsHumanPrompt() && (directChild || m.ChildWorkID == "") && m.Content != "" {
			h.Requests = append(h.Requests, m.Content)
		}
	}
	return h
}
