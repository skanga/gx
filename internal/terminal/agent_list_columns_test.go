package terminal

import (
	"slices"
	"strings"
	"testing"

	"github.com/rivo/uniseg"

	"gx/internal/session"
	"gx/internal/syntax"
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

func TestAgentColorsRespectSelectionAndClipping(t *testing.T) {
	p, ok := syntax.ParsePalette([]byte(`{"colors":{"agent_2":"#123456","agent_5":{"fg":"#fedcba","bold":true}}}`), true)
	if !ok {
		t.Fatal("palette")
	}
	rows := []agentListRow{
		{agent: session.LiveAgent{Name: "main"}, cells: [5]string{"main", "intro"}},
		{agent: session.LiveAgent{Name: "scout"}, cells: [5]string{"└ scout", "scout"}},
	}
	lines := []string{"› main  intro", "  └ scout  scout"}
	paintAgentRows(lines, rows, 0, p)
	dim, _ := p.Style("dim", "", "")
	if lines[0] != p.Paint("selected_completion", "› main  intro") || lines[1] != p.Paint("dim", "  └ "+p.Paint("agent_5", "scout")+dim+"  scout") {
		t.Fatal(lines)
	}
	lines = []string{"  main", "  └ sc"}
	paintAgentRows(lines, rows, -1, p)
	if !strings.Contains(lines[1], p.Paint("agent_5", "sc")) || strings.Contains(lines[1], "out") {
		t.Fatal(lines)
	}
}

func TestAgentMessageColors(t *testing.T) {
	palette, ok := syntax.ParsePalette([]byte(`{"colors":{"agent_4":"#112233"}}`), true)
	if !ok {
		t.Fatal("palette")
	}
	t.Setenv("TERM", "xterm")
	t.Setenv("NO_COLOR", "")
	term := Terminal{raw: true, themePalette: &palette}
	result := `{"delivery":"not_applied"}`
	plain := "Feedback to to not applied"
	want := "Feedback to " + palette.Paint("agent_4", "to") + " not applied"
	if got := term.agentMessageLine("to", result, false); got != want {
		t.Fatalf("%q", got)
	}
	entry := subagentMessageEntry("to", result, false)
	pager := transcriptPager{entries: []transcriptEntry{entry}, cache: map[int][]string{}, palette: palette, color: true, width: 80}
	if got := pager.rowsAt(0); len(got) != 1 || got[0] != want || entry.text != plain {
		t.Fatal(got, entry.text)
	}
	if got := term.agentMessageLine("bad\x1b[31m", result, false); strings.Contains(got, "\x1b") {
		t.Fatalf("unsafe target %q", got)
	}
	t.Setenv("NO_COLOR", "1")
	if got := term.agentMessageLine("to", result, false); got != plain {
		t.Fatalf("%q", got)
	}
}
