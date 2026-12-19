package session

import (
	"strings"
	"time"
)

// MemoryEditorRecord keeps conversation state between opens on one ACP stream.
// The server transfers ownership after stopping the previous agent. Runtime
// resources such as shell jobs, prompt caches and locks stay with that agent.
type MemoryEditorRecord struct {
	state     snapshot
	children  map[string]*Session
	Title     string
	Updated   int64
	Workspace string
}

func ValidEditorID(id string) bool {
	return sessionIDPattern.MatchString(id) && id != "." && id != ".." && !strings.EqualFold(id, "v2")
}

func (s *Session) ParkEditor() MemoryEditorRecord {
	title, updated := s.DisplayMetadata()
	s.mu.Lock()
	defer s.mu.Unlock()
	return MemoryEditorRecord{state: s.state, children: s.memoryChildren, Title: title, Updated: updated.UnixMilli(), Workspace: s.state.Repository}
}

// StartMemoryEditor runs before the new agent is published or starts work.
func (s *Session) StartMemoryEditor(id string, record *MemoryEditorRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory || id != "" && !ValidEditorID(id) {
		return ErrInvalidSessionID
	}
	if record != nil {
		if record.Workspace != s.state.Repository || id == "" {
			return ErrInvalidSessionID
		}
		s.state, s.memoryChildren = record.state, record.children
	}
	if id != "" {
		s.id = id
	}
	if s.state.ActiveAt == 0 {
		s.state.ActiveAt = time.Now().UnixNano()
	}
	return nil
}

// MemoryEditorPage uses the same ordering, cursor and path rules as disk-backed sessions.
func MemoryEditorPage(parked map[string]MemoryEditorRecord, active *Session, cwd string, after int64, afterID string) Page {
	var page Page
	cwd = editorWorkspaceFilter(cwd)
	add := func(id string, r MemoryEditorRecord) {
		if cwd != "" && cwd != r.Workspace {
			return
		}
		if afterID != "" && (r.Updated > after || r.Updated == after && id >= afterID) {
			return
		}
		row := Summary{ID: id, Workspace: r.Workspace, Updated: r.Updated}
		row.Title = r.Title
		page.Sessions = append(page.Sessions, row)
	}
	for id, r := range parked {
		add(id, r)
	}
	if active != nil {
		add(active.ID(), active.ParkEditor())
	}
	sortSummaries(page.Sessions)
	page.limitRows(100)
	return page
}
