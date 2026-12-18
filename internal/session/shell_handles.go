package session

import (
	"regexp"
	"slices"
	"strings"

	"gx/internal/model"
)

const staleShellNote = "Runtime context: Some earlier shell session_id handles no longer exist in this gx process. Stopping or interacting with those handles will fail. Commands normally terminate when gx exits, but can survive an unclean exit. Check for a surviving process before starting a duplicate. Start fresh shell sessions instead of reusing missing handles."

var shellHandle = regexp.MustCompile(`"session_id"\s*:\s*"(shell-[A-Za-z0-9_-]+)"`)

// PrepareShellHandles checks the registry once per open. Switching sessions
// in the same process can leave background commands available for polling.
func (s *Session) PrepareShellHandles(known func(string) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if s.shellJobsChecked || !next.TurnRunning || len(next.Messages) == 0 {
		return nil
	}
	if missingShellHandle(next.Messages, known) {
		next.Messages = slices.Clone(next.Messages)
		last := &next.Messages[len(next.Messages)-1]
		last.BoundaryNotes = append(slices.Clip(last.BoundaryNotes), model.BoundaryNote{Text: staleShellNote, Sources: []model.NoteSource{}})
		if err := s.saveMetadata(next); err != nil {
			return err
		}
	}
	s.shellJobsChecked = true
	return nil
}

func missingShellHandle(messages []model.Message, known func(string) bool) bool {
	missing := func(text string) bool {
		if !strings.Contains(text, "session_id") {
			return false
		}
		text = strings.ReplaceAll(text, `\"`, `"`)
		for _, match := range shellHandle.FindAllStringSubmatch(text, -1) {
			if !known(match[1]) {
				return true
			}
		}
		return false
	}
	for _, m := range messages {
		if m.Role == "tool" && missing(m.Content) {
			return true
		}
		for _, call := range m.Calls {
			if missing(call.Arguments) {
				return true
			}
		}
	}
	return false
}
