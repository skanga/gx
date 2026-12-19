package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"gx/internal/model"
)

type forkChild struct {
	Name, ID string
	Working  bool `json:",omitempty"`
}

type turnSeal struct {
	// The catalog counts each editor continuation. Inspection joins the
	// interrupted segments into one logical turn.
	EditorContinuations uint8 `json:",omitempty"`
	// fx writes a changed language after committing the turn. Forks stop
	// at the commit and inherit the preference in effect at that boundary.
	ForkLanguage string      `json:",omitempty"`
	FinishedAt   int64       `json:",omitempty"`
	Children     []forkChild `json:",omitempty"`
	End          int
	Digest       string
	Interrupted  bool `json:",omitempty"`
}

// Hash messages and their tool ledger together, including edits and full
// outputs. Checkpoints and session preferences can change between turns.
func (s snapshot) turnDigest(start int, seal turnSeal, ops map[string]Operation) string {
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	encoder.Encode(s.Repository)
	encoder.Encode(start)
	encoder.Encode(seal.End)
	encoder.Encode(seal.Interrupted)
	if seal.FinishedAt != 0 {
		encoder.Encode(seal.FinishedAt)
		encoder.Encode(seal.Children)
	}
	for _, m := range s.Messages[start:seal.End] {
		encoder.Encode(m)
		if m.Role == "tool" {
			op, ok := ops[m.ToolCallID]
			encoder.Encode(ok)
			if ok {
				encoder.Encode(op)
			}
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (s snapshot) operationIndex() map[string]Operation {
	ops := make(map[string]Operation, len(s.Operations))
	for _, op := range s.Operations {
		ops[op.Call.ID] = op
	}
	return ops
}

func (s snapshot) forkRoster() []forkChild {
	var roster []forkChild
	for _, name := range orderedChildren(s.Children, s.ChildOrder) {
		id := s.Children[name]
		working := slices.ContainsFunc(s.ChildTasks, func(t ChildTask) bool { return t.ChildID == id })
		roster = append(roster, forkChild{Name: name, ID: id, Working: working})
	}
	return roster
}

func (s *snapshot) sealFinishedTurns() {
	start := 0
	if n := len(s.TurnSeals); n > 0 {
		last := s.TurnSeals[n-1]
		start = last.End
		// Resolving pending calls can append tool results after interruption.
		// Extend that interrupted turn until the next user prompt starts.
		if last.Interrupted && start < len(s.Messages) && s.Messages[start].Role != "user" {
			s.TurnSeals = s.TurnSeals[:n-1]
			start = 0
			if n > 1 {
				start = s.TurnSeals[n-2].End
			}
		}
	}
	var ops map[string]Operation
	seal := func(end int, interrupted bool) {
		if ops == nil {
			ops = s.operationIndex()
			s.TurnSeals = slices.Clip(s.TurnSeals)
		}
		item := turnSeal{End: end, Interrupted: interrupted, FinishedAt: s.ActiveAt, ForkLanguage: s.Language}
		item.Children = s.forkRoster()
		item.Digest = s.turnDigest(start, item, ops)
		s.TurnSeals = append(s.TurnSeals, item)
		start = end
	}
	for i := start; i < len(s.Messages); i++ {
		m := s.Messages[i]
		if m.Role == "user" && i > start {
			seal(i, true)
		}
		if m.EndsTurn() {
			seal(i+1, false)
		}
	}
	if s.Interrupted && len(s.Messages) > start {
		seal(len(s.Messages), true)
	}
}

func (s snapshot) verifiedTurns() (int, int) {
	start := 0
	if len(s.TurnSeals) == 0 {
		return 0, 0
	}
	ops := s.operationIndex()
	for i, seal := range s.TurnSeals {
		if seal.End <= start || seal.End > len(s.Messages) || seal.Digest == "" || seal.Digest != s.turnDigest(start, seal, ops) {
			return i, start
		}
		start = seal.End
	}
	return len(s.TurnSeals), start
}

func (s *snapshot) trimSeals(end int) {
	for i, seal := range s.TurnSeals {
		if seal.End > end {
			s.TurnSeals = s.TurnSeals[:i]
			return
		}
	}
}

// EditorTranscript returns the history and each interrupted turn's final
// status at the same revision. The key is the last message of the turn.
func (s *Session) EditorTranscript() ([]model.Message, []Operation, map[int]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	notices := make(map[int]string)
	end := s.state.visitInterruptedTurns(func(last int, status string) { notices[last] = status })
	if s.state.stoppedBeforeFinish() && end < len(s.state.Messages) {
		notices[len(s.state.Messages)-1] = "gx stopped before this turn finished"
	}
	return s.cloneMessages(), s.cloneOperations(), notices
}

// The saved turn boundary also identifies a cancellation before the first reply.
// Annotate only display copies so provider history and journal digests stay stable.
func (s snapshot) markTranscriptInterruptions(messages []model.Message) {
	s.visitInterruptedTurns(func(last int, status string) { messages[last].TranscriptInterruption = status })
}

func (s snapshot) visitInterruptedTurns(visit func(last int, status string)) int {
	start := 0
	for _, seal := range s.TurnSeals {
		if seal.End <= start || seal.End > len(s.Messages) {
			break
		}
		if seal.Interrupted {
			status := "Cancelled"
			last := &s.Messages[seal.End-1]
			details := s.Messages[start].InterruptionDetails
			if (details != nil && details.TerminalReason == "failed") || (last.TurnSummary != nil && last.TurnSummary.Failed) {
				status = "Failed"
			}
			visit(seal.End-1, status)
		}
		start = seal.End
	}
	return start
}
