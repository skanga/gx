package terminal

import (
	"encoding/json"
	"fmt"
	"strings"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"

	"github.com/charmbracelet/x/term"
	"github.com/rivo/uniseg"
)

type turnRecap struct {
	changed, read            map[string]bool
	commands, added, removed int
}

func (r *turnRecap) observe(op session.Operation) {
	op.Call = workspace.CarriedTool(op.Call)
	if op.Status != "completed" && !op.HasShellResult() {
		return
	}
	switch op.Call.Name {
	case "shell":
		run, err := workspace.ParseShellRun(op.Call.Arguments)
		if err == nil && run.Action == "run" {
			r.commands++
		}
	case "edit_file", "write_file":
		stats := op.EditSummary()
		if stats == nil {
			return
		}
		if r.changed == nil {
			r.changed = map[string]bool{}
		}
		path := op.Target
		if path == "" {
			path = stats.Path
		}
		r.changed[path] = true
		r.added += stats.Added
		r.removed += stats.Removed
	case "read_file":
		var args struct{ Path string }
		if json.Unmarshal([]byte(op.Call.Arguments), &args) != nil || args.Path == "" {
			return
		}
		if r.read == nil {
			r.read = map[string]bool{}
		}
		r.read[args.Path] = true
	}
}

func recapCount(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func (r turnRecap) prefix() string {
	var parts []string
	if n := len(r.changed); n > 0 {
		changed := recapCount(n, "file changed", "files changed")
		if r.added > 0 {
			changed += fmt.Sprintf(" +%d", r.added)
		}
		if r.removed > 0 {
			changed += fmt.Sprintf(" -%d", r.removed)
		}
		parts = append(parts, changed)
	}
	if r.commands > 0 {
		verb := "ran"
		if len(parts) == 0 {
			verb = "Ran"
		}
		parts = append(parts, verb+" "+recapCount(r.commands, "command", "commands"))
	}
	if len(parts) == 0 && len(r.read) > 0 {
		parts = append(parts, "Explored "+recapCount(len(r.read), "file", "files"))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " · ") + " · "
}

func (t *Terminal) showTurnRecap(r turnRecap, summary model.TurnSummary) {
	prefix, totals := r.prefix(), turnDurationAndTokens(summary)
	layout := func(width int) string {
		line := "  " + prefix + totals
		if width > 0 && uniseg.StringWidth(line) > width {
			line = "  " + totals
		}
		return line + "\n"
	}
	width, _, _ := term.GetSize(t.fd)
	t.printWithLayout(layout(width), layout)
}
