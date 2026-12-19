package terminal

import (
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/syntax"
)

func TestMCPApprovalPreview(t *testing.T) {
	preview := func(raw string) string {
		return toolApprovalMenu(agent.ApprovalPrompt{MCPCall: true, Call: model.Call{Name: "mcp_fixture_echo", Arguments: raw}}).mcp.arguments
	}
	for _, tc := range []struct{ raw, want string }{
		{"{\"text\":\"\x1b\n\xff sentinel\"}", `{"text":"\x1b\x0a\xff sentinel"}`},
		{"a\u202eb\u009b", `a\u{202e}b\u{009b}`},
		{strings.Repeat("x", 4091) + "\x1bmore", strings.Repeat("x", 4091) + "..."},
		{strings.Repeat("x", 4093) + "界", strings.Repeat("x", 4093) + "界"},
	} {
		if got := preview(tc.raw); got != tc.want {
			t.Errorf("got %q, want %q", got[max(0, len(got)-35):], tc.want[max(0, len(tc.want)-35):])
		}
	}
}

func TestApprovalHintFitsDecision(t *testing.T) {
	menu := newApprovalMenu("workspace")
	menu.setFeedback = func(string) {}
	for _, selected := range []int{0, 1, 2} {
		menu.selected = selected
		for _, width := range []int{28, 40, 60, 80, 120} {
			rows := menu.rows(width, 6, "", syntax.Palette{})
			hint := rows[len(rows)-1]
			if blockWidth(hint) > width || !strings.Contains(hint, "Enter confirm") || !strings.Contains(hint, "Esc cancel") {
				t.Errorf("width %d: %q", width, hint)
			}
			if width == 120 && (strings.Contains(hint, "Tab amend") != (selected != 1) || strings.Contains(hint, "Tab options") != (selected == 1)) {
				t.Errorf("choice %d: %q", selected, hint)
			}
		}
	}
}

func TestApprovalTabWithoutAmendment(t *testing.T) {
	m := newApprovalMenu("workspace")
	if m.editFeedback(inputEvent{pasted: true, key: '\t'}) || m.selected != 2 {
		t.Fatal("paste moved selection")
	}
	for _, want := range []int{0, 1, 2} {
		if !m.editFeedback(inputEvent{key: '\t'}) || m.selected != want || m.editing {
			t.Fatalf("selection %d, want %d", m.selected, want)
		}
	}
}

func TestMCPApprovalPreviewRows(t *testing.T) {
	r := mcpReview{name: "docs.search", arguments: `{"text":"\x1b\x0a\xff sentinel"}`, target: "MCP server docs"}
	wide := r.previewRows(120, 5, "")
	if len(wide) != 5 || !strings.HasSuffix(wide[4], "Arguments for this request: "+r.arguments) {
		t.Fatal(wide)
	}
	for room := 1; room <= 6; room++ {
		rows := r.previewRows(24, room, "Approval for reviewer")
		last := rows[len(rows)-1]
		if len(rows) > room || !strings.Contains(last, "docs.search") || !strings.HasSuffix(last, "…") || blockWidth(last) != 24 {
			t.Fatal(rows)
		}
	}
}
