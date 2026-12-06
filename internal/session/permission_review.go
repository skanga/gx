package session

import (
	"slices"

	"gx/internal/model"
)

// ReviewResult carries the recorded operation identity. Output cannot claim
// to be a permission decision or a user's answer by copying its JSON.
type ReviewResult struct {
	ID, Tool, Content string
	Answered          bool
}

func (s *Session) PermissionReviewContext(callID string) (request string, results []ReviewResult, olderOmitted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := s.state.Messages
	start := len(messages) - 1
	for start >= 0 && messages[start].Role != "user" {
		start--
	}
	if start < 0 {
		return "", nil, false
	}
	// Report turns and child approval notices have a user role for scheduling.
	// Only a human-authored prompt supplies the reviewer's request.
	for i := start; i >= 0; i-- {
		if messages[i].Role == "user" && !messages[i].ChildMail {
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
		m := turn[i]
		if m.Role != "tool" || m.ToolCallID == "" {
			continue
		}
		r := ReviewResult{ID: m.ToolCallID, Tool: "unknown", Content: m.Content}
		match := opIndex
		for match >= 0 && ops[match].Call.ID != m.ToolCallID {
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
