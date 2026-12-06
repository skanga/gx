package terminal

import (
	"strings"
	"testing"

	"github.com/rivo/uniseg"
)

func TestAgentListColumnPriority(t *testing.T) {
	rows := []agentListRow{
		{cells: [5]string{"main", "Fix the login bug", "working", "fixture", ""}},
		{cells: [5]string{"└ tester", "Review the parser changes", "idle", agentModelLabel("anthropic/claude-opus-4-7", "high"), "auditor"}},
	}
	for _, tc := range []struct {
		width          int
		model, profile bool
	}{
		{80, true, true}, {55, true, false}, {38, false, false},
	} {
		cols := agentColumnWidths(rows, tc.width)
		line := rows[1].line(cols, true)
		if strings.Contains(line, "opus 4-7 high") != tc.model || strings.Contains(line, "auditor") != tc.profile ||
			!strings.Contains(line, "Review") || !strings.Contains(line, "idle") || uniseg.StringWidth(line) > tc.width {
			t.Fatalf("width %d: %q", tc.width, line)
		}
	}
}
