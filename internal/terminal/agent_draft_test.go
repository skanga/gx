package terminal

import (
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/session"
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

func TestChildSlashRouting(t *testing.T) {
	list := agentList{drafts: make(map[string]*composer), selected: "child"}
	skill := func(prompt string) bool { return prompt == "/review" }
	for _, prompt := range []string{"/review", "/review this", "/tmp/example.go", "plain text"} {
		if list.localSlashCommand(prompt, skill) {
			t.Errorf("intercepted prompt %q", prompt)
		}
	}
	for _, prompt := range []string{"/login provider api-key", "/fork", "/continue"} {
		list.draft().set(prompt)
		if !list.localSlashCommand(prompt, skill) || list.draft().expandedDraft() != "" || strings.Contains(list.notice, "api-key") {
			t.Errorf("unexpected routing for %q: %q", prompt, list.notice)
		}
	}
}

func TestChildModelStatusFollowsSelection(t *testing.T) {
	list := agentList{drafts: make(map[string]*composer), selected: "one", labels: map[string]session.AgentDisplayLabels{
		"one": {Model: "vendor/test", Effort: "high", Speed: "fast"},
		"two": {Model: "other", Effort: "auto", Speed: "normal"},
	}}
	list.draft().setDraft("keep this")
	lines := list.footer(12, 80, agent.ActivityNote{}, false)
	if lines[len(lines)-2] != "vendor/test · high · ⚡︎ fast" || lines[len(lines)-1] != "> keep this" {
		t.Fatal(lines)
	}
	lines = list.footer(4, 80, agent.ActivityNote{}, false)
	if len(lines) != 2 || lines[1] != "> keep this" {
		t.Fatal(lines)
	}
	list.selected = "two"
	if got := list.childModelStatus(); got != "other" {
		t.Fatal(got)
	}
}
