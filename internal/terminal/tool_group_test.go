package terminal

import (
	"gx/internal/model"
	"gx/internal/session"
	"testing"
)

func TestCollapsedToolStory(t *testing.T) {
	var g toolGroup
	g.add(model.Call{Name: "shell"}, "completed", `{"exit_code":0}`, nil)
	g.add(model.Call{Name: "shell"}, "completed", `{"exit_code":1}`, nil)
	if got := g.header(); got != "● Ran commands ✗\n" {
		t.Fatal(got)
	}
	g = toolGroup{}
	g.add(model.Call{Name: "read_file"}, "completed", "source", nil)
	g.add(model.Call{Name: "shell"}, "completed", `{"exit_code":0}`, nil)
	g.add(model.Call{Name: "edit_file"}, "completed", "patch", &session.EditSummary{Added: 1, Removed: 1})
	g.add(model.Call{Name: "search"}, "completed", "found", nil)
	if got := g.header(); got != "● Edited a file +1 -1, ran a command, read a file, and more ✓\n" {
		t.Fatal(got)
	}
}
