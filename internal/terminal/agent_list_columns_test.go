package terminal

import (
	"slices"
	"strings"
	"testing"

	"github.com/rivo/uniseg"

	"gx/internal/session"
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

func TestOrderAgentBranches(t *testing.T) {
	children := []session.LiveAgent{
		{ID: "old", State: "idle"}, {ID: "first worker", State: "working 3s"},
		{ID: "recent", State: "idle"}, {ID: "second worker", State: "working"},
		{ID: "lead", State: "idle", Agents: []session.LiveAgent{
			{ID: "peer", State: "working"}, {ID: "helper", State: "idle", Agents: []session.LiveAgent{
				{ID: "reviewer", State: "needs approval"},
			}},
		}},
		{ID: "question", State: "has a question"},
	}
	replies := map[string]int64{"recent": 50, "old": 20, "second worker": 100, "question": 200}
	orderAgentBranches(children, func(a *session.LiveAgent) int64 { return replies[a.ID] })
	var list agentList
	list.addChildren(children, "")
	var got []string
	for _, row := range list.rows {
		got = append(got, row.agent.ID)
	}
	want := []string{"lead", "helper", "reviewer", "peer", "question", "first worker", "second worker", "recent", "old"}
	if !slices.Equal(got, want) || children[0].State != "idle" {
		t.Fatalf("roster %v, lead state %q", got, children[0].State)
	}
}
