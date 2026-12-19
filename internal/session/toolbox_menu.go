package session

import (
	"slices"

	"gx/internal/model"
)

// PrepareToolboxMenu keeps the first advertised menu and records changes on
// the request boundary at which the model learns of them.
func (s *Session) PrepareToolboxMenu(menu model.ToolboxMenu, changeNote func() string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	saved := savedToolboxMenu(next, len(next.Messages))
	user := len(next.Messages) - 1
	for user >= 0 && next.Messages[user].Role != "user" {
		user--
	}
	if !next.TurnRunning || user < 0 {
		return nil
	}
	if saved == nil {
		next.Messages = slices.Clone(next.Messages)
		next.Messages[user].ToolboxMenu = &menu
		return s.saveMetadata(next)
	}
	hash := saved.EntriesHash
	start := 0
	count := len(next.Checkpoints)
	if count > 0 {
		cp := next.Checkpoints[count-1]
		start = cp.End
		if cp.WithinTurn {
			for start > 0 {
				start--
				if next.Messages[start].Role == "user" {
					break
				}
			}
		}
		if first := next.Checkpoints[0].FX; first != nil && first.PortableCounts != nil {
			count += first.PortableCounts.Count - 1
		}
	}
	for _, m := range next.Messages[start:] {
		if noted := m.ToolboxNoted; noted != nil && noted.CompactionCount >= uint64(count) {
			hash = noted.EntriesHash
		}
	}
	if hash == menu.EntriesHash {
		return nil
	}
	next.Messages = slices.Clone(next.Messages)
	next.Messages[user].ToolboxNoted = &model.ToolboxNoted{EntriesHash: menu.EntriesHash, CompactionCount: uint64(count)}
	if n := len(next.Checkpoints); n > 0 && next.Checkpoints[n-1].WithinTurn && next.Checkpoints[n-1].End == len(next.Messages) {
		next.Checkpoints = slices.Clone(next.Checkpoints)
		next.Checkpoints[n-1].ToolboxChange = changeNote()
		return s.saveMetadata(next)
	}
	last := &next.Messages[len(next.Messages)-1]
	last.BoundaryNotes = append(slices.Clone(last.BoundaryNotes), model.BoundaryNote{Text: changeNote(), Sources: []model.NoteSource{}})
	return s.saveMetadata(next)
}
