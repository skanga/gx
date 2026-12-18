package session

import (
	"fmt"
	"strings"

	"gx/internal/model"
	"gx/internal/session/diff"
)

type EditSummary struct {
	Path           string
	Added, Removed int
}

// FormatEdit renders the exact stored snapshots, including a missing final newline.
func FormatEdit(e model.Edit) string {
	patch, _ := FormatEditWithSummary(e)
	return patch
}

// FormatEditWithSummary counts changed lines while rendering the same patch used for review.
func FormatEditWithSummary(e model.Edit) (string, EditSummary) {
	summary := EditSummary{Path: e.Path}
	before := "a/" + e.Path
	if e.Created {
		before = "/dev/null"
		if e.After == "" {
			return fmt.Sprintf("Created empty file %s\n", e.Path), summary
		}
	}
	patch, added, removed := diff.Diff(before, []byte(e.Before), "b/"+e.Path, []byte(e.After))
	summary.Added, summary.Removed = added, removed
	return string(patch), summary
}

// Diff combines consecutive versions of each file. If another writer changed a
// file between gx edits, retain both patches against their own original inputs.
func (s *Session) Diff() string {
	type change struct {
		edit   model.Edit
		review string
	}
	var edits []change
	var shell []string
	latest := map[string]int{}
	for _, op := range s.Operations() {
		if op.Call.Name == "shell" {
			shell = append(shell, fmt.Sprintf("  %s (%s) %s", op.Call.ID, op.Status, op.Call.Arguments))
		}
		if op.Edit == nil {
			if path, review := op.ImportedFileReview(); review != "" {
				edits = append(edits, change{review: review})
				delete(latest, path)
			}
			continue
		}
		edit := *op.Edit
		if i, ok := latest[edit.Path]; ok && !edit.Created && edits[i].edit.After == edit.Before {
			edits[i].edit.After = edit.After
			continue
		}
		latest[edit.Path] = len(edits)
		edits = append(edits, change{edit: edit})
	}
	var out strings.Builder
	for _, e := range edits {
		if e.review != "" {
			out.WriteString(e.review)
		} else {
			out.WriteString(FormatEdit(e.edit))
		}
	}
	if out.Len() == 0 {
		out.WriteString("No recorded file edits.\n")
	}
	if len(shell) > 0 {
		out.WriteString("\nShell activity (file changes may have other authors)\n")
		out.WriteString(strings.Join(shell, "\n"))
		out.WriteByte('\n')
	}
	return out.String()
}

// PopUndo consumes one entry even if the filesystem can no longer restore it.
// The recorded operation remains part of the session's historical diff.
func (s *Session) PopUndo() (string, model.Edit, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := len(s.undo) - 1
	if last < 0 {
		return "", model.Edit{}, false
	}
	op := s.state.Operations[s.undo[last]]
	s.undo = s.undo[:last]
	return op.Target, *op.Edit, true
}

// CopyReplies selects completed, nonempty assistant replies newest first.
func (s *Session) CopyReplies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyReplies(s.state.Messages)
}

// CopyReplies reads a saved child conversation without taking its writer lock.
func (a LiveAgent) CopyReplies() (string, []string) {
	_, messages, _, err := a.Transcript(nil)
	if err != nil {
		return "", nil
	}
	return a.ID, copyReplies(messages)
}

func copyReplies(messages []model.Message) []string {
	var replies []string
	for i := len(messages) - 1; i >= 0 && len(replies) < 3; i-- {
		m := messages[i]
		if m.EndsTurn() && m.Content != "" {
			replies = append(replies, model.JoinedReply(messages, i))
		}
	}
	return replies
}
