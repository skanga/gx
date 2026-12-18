package terminal

import (
	"strings"
	"testing"

	"gx/internal/agent"
)

func TestChildDraftViewport(t *testing.T) {
	list := agentList{drafts: make(map[string]*composer), selected: "child"}
	c := list.draft()
	c.setDraft("first\nsecond\nthird")
	check := func(height, width int, want string) {
		t.Helper()
		lines := list.footer(height, width, agent.ActivityNote{}, false)
		if len(lines) > height-2 || !strings.Contains(strings.Join(lines, "|"), want) {
			t.Fatalf("%dx%d: %q, want %q", width, height, lines, want)
		}
	}
	check(7, 20, "> third")
	c.edit(up)
	check(7, 20, "> second")
	check(20, 20, "  first|> second|  third")
	c.setDraft("abcd界ef")
	check(7, 6, "> 界ef")
	c.edit(up)
	check(7, 6, "> abcd")
	check(20, 20, "> abcd界ef")
}
