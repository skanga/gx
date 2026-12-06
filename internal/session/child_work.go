package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// ChildWork describes a child's original task and its last settled work.
type ChildWork struct {
	Purpose, Outcome string
}

func childPurpose(task string) string {
	for _, line := range strings.FieldsFunc(task, func(r rune) bool { return r < 32 || r == 127 }) {
		line = strings.Trim(line, " ")
		if line == "" {
			continue
		}
		if len(line) <= 100 {
			return line
		}
		end := 97
		for !utf8.RuneStart(line[end]) {
			end--
		}
		return strings.TrimRight(line[:end], " ") + "…"
	}
	return ""
}

func (s snapshot) childWork() ChildWork {
	if s.ChildWork != nil {
		return *s.ChildWork
	}
	var work ChildWork
	for _, m := range s.Messages {
		if m.Role == "user" {
			work.Purpose = childPurpose(m.Content)
			break
		}
	}
	if n := len(s.TurnSeals); n > 0 {
		work.Outcome = "completed"
		if s.TurnSeals[n-1].Interrupted {
			work.Outcome = "interrupted"
		}
	}
	return work
}

func (s *Session) SetChildWork(task, outcome string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	work := s.state.childWork()
	if work.Purpose == "" {
		work.Purpose = childPurpose(task)
	}
	if outcome != "" {
		work.Outcome = outcome
	}
	if s.state.ChildWork != nil && *s.state.ChildWork == work {
		return nil
	}
	next := s.state
	next.ChildWork = &work
	return s.saveMetadata(next)
}

func (s *Session) CurrentChildWork() ChildWork {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.childWork()
}

// SavedChildWork inspects the child's transcript without opening a writer or
// publishing a live lease when a resumed parent asks for status.
func (s *Session) SavedChildWork(name string) (ChildWork, error) {
	s.mu.Lock()
	id, ok := s.state.Children[name]
	root := filepath.Dir(filepath.Dir(filepath.Dir(s.path)))
	repo := s.state.workspace()
	s.mu.Unlock()
	if !ok || !validID(id) {
		return ChildWork{}, os.ErrNotExist
	}
	root, err := childProfile(root, s.id, false)
	if err != nil {
		return ChildWork{}, err
	}
	state, err := readSnapshot(root, repo, id)
	if err != nil {
		return ChildWork{}, err
	}
	return state.childWork(), nil
}

// SaveChildReport records a finished report before waking the parent.
func (s *Session) SaveChildReport(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.ChildReports = append(slices.Clip(next.ChildReports), text)
	return s.saveMetadata(next)
}

func (s *Session) PendingChildReports() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.state.ChildReports)
}

// Reports arrive in completion order. Approval notices can interleave with
// them and have no entry in the finished-report queue.
func (s *snapshot) takeChildReport(text string) {
	if len(s.ChildReports) > 0 && s.ChildReports[0] == text {
		s.ChildReports = s.ChildReports[1:]
	}
}
