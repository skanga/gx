package session

import (
	"slices"
	"strings"

	"gx/internal/model"
)

// runtimeHistory finds the frozen instructions and the latest change that the
// next request will actually replay. Messages before the checkpoint are archived.
func runtimeHistory(state snapshot) (base, latest string) {
	start := 0
	if n := len(state.Checkpoints); n > 0 {
		c := state.Checkpoints[n-1]
		base, latest, start = c.RuntimeBase, c.RuntimeBase, c.End
		if c.RuntimeUpdate != "" {
			latest = c.RuntimeUpdate
		}
	}
	for _, m := range state.Messages[start:] {
		if base == "" && m.RuntimeBase != "" {
			base, latest = m.RuntimeBase, m.RuntimeBase
		}
		for _, note := range m.BoundaryNotes {
			if value, ok := strings.CutPrefix(note.Text, runtimeUpdatePrefix); ok {
				if value, ok = strings.CutSuffix(value, runtimeUpdateSuffix); ok {
					latest = value
				}
			}
		}
		if m.RuntimeUpdate != "" {
			latest = m.RuntimeUpdate
		}
	}
	return base, latest
}

// PrepareRuntimeContext records changes on the active request boundary, so a
// later request or fork can replay them at their original position.
func (s *Session) PrepareRuntimeContext(current string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	base, latest := runtimeHistory(next)
	if current == latest || !next.TurnRunning || len(next.Messages) == 0 {
		return base, nil
	}
	n := len(next.Checkpoints)
	// Legacy replies were produced without a runtime header. Keep that prefix
	// intact and introduce the context as a note at the next request.
	capture := base == "" && latest == "" && n == 0 &&
		!slices.ContainsFunc(next.Messages, func(m model.Message) bool { return m.Role == "assistant" })
	if n > 0 && next.Checkpoints[n-1].End == len(next.Messages) {
		next.Checkpoints = slices.Clone(next.Checkpoints)
		c := &next.Checkpoints[n-1]
		c.RuntimeUpdate = current
	} else {
		next.Messages = slices.Clone(next.Messages)
		m := &next.Messages[len(next.Messages)-1]
		if capture {
			m.RuntimeBase, base = current, current
		} else {
			m.RuntimeUpdate = current
		}
	}
	return base, s.saveMetadata(next)
}

const runtimeUpdatePrefix = "<fx-context-update>\nThe runtime context changed during this session. These blocks replace the turn context and runtime notes in the instructions above, and any earlier update:\n\n"
const runtimeUpdateSuffix = "\n</fx-context-update>"

func runtimeUpdateMessage(value string) model.Message {
	return model.Message{Role: "system", RuntimeNote: true, Content: runtimeUpdatePrefix + value + runtimeUpdateSuffix}
}

// ScopedRuleStamps separates notes from earlier turns and the active turn.
// Compacted-away rules must reach the model again before a tool uses them.
func (s *Session) ScopedRuleStamps() (prior, current map[string]uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prior, current = make(map[string]uint64), make(map[string]uint64)
	start := 0
	if n := len(s.state.Checkpoints); n > 0 {
		start = s.state.Checkpoints[n-1].End
	}
	turn := len(s.state.Messages)
	for turn > start {
		turn--
		if s.state.Messages[turn].Role == "user" {
			break
		}
	}
	for i, m := range s.state.Messages[start:] {
		stamps := prior
		if start+i >= turn {
			stamps = current
		}
		for _, note := range m.BoundaryNotes {
			for _, src := range note.Sources {
				stamps[src.Path] = src.Stamp
			}
		}
	}
	return prior, current
}
