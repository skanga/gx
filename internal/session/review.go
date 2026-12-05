package session

import (
	"fmt"
	"strings"

	"gx/internal/model"
	"gx/internal/session/diff"
)

// FormatEdit renders the exact stored snapshots, including a missing final newline.
func FormatEdit(e model.Edit) string {
	before := "a/" + e.Path
	if e.Created {
		before = "/dev/null"
		if e.After == "" {
			return fmt.Sprintf("Created empty file %s\n", e.Path)
		}
	}
	return string(diff.Diff(before, []byte(e.Before), "b/"+e.Path, []byte(e.After)))
}

// Diff combines consecutive versions of each file. If another writer changed a
// file between gx edits, retain both patches against their own original inputs.
func (s *Session) Diff() string {
	var edits []model.Edit
	var shell []string
	latest := map[string]int{}
	for _, op := range s.Operations() {
		if op.Call.Name == "shell" {
			shell = append(shell, fmt.Sprintf("  %s (%s) %s", op.Call.ID, op.Status, op.Call.Arguments))
		}
		if op.Edit == nil {
			continue
		}
		edit := *op.Edit
		if i, ok := latest[edit.Path]; ok && !edit.Created && edits[i].After == edit.Before {
			edits[i].After = edit.After
			continue
		}
		latest[edit.Path] = len(edits)
		edits = append(edits, edit)
	}
	var out strings.Builder
	for _, e := range edits {
		out.WriteString(FormatEdit(e))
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
