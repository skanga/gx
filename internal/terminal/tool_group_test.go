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
	if got := g.header(true); got != "● Ran commands ✗\n" {
		t.Fatal(got)
	}
	g = toolGroup{}
	g.add(model.Call{Name: "read_file"}, "completed", "source", nil)
	g.add(model.Call{Name: "shell"}, "completed", `{"exit_code":0}`, nil)
	g.add(model.Call{Name: "edit_file"}, "completed", "patch", &session.EditSummary{Added: 1, Removed: 1})
	g.add(model.Call{Name: "search"}, "completed", "found", nil)
	if got := g.header(true); got != "● Edited a file +1 -1, ran a command, read a file, and more ✓\n" {
		t.Fatal(got)
	}
}

func TestExpandedBuildStory(t *testing.T) {
	var g toolGroup
	shell := func(args, result string) { g.add(model.Call{Name: "shell", Arguments: args}, "completed", result, nil) }
	shell(`{"command":"sh check.sh status"}`, `{"exit_code":0}`)
	shell(`{"command":"sh check.sh remote"}`, `{"exit_code":0}`)
	shell(`{"command":"sh build.sh"}`, `{"exit_code":1,"output":"Expected 1 arguments, but got 3.\n"}`)
	if got := g.text(false); got != "● Ran commands ✗\n├ Ran sh check.sh · 2 calls\n└ Exited 1 sh build.sh · Expected 1 arguments, but got 3.\n" {
		t.Fatal(got)
	}
	g = toolGroup{}
	g.add(model.Call{Name: "grep_files", Arguments: `{"pattern":"createWindow("}`}, "completed", "", nil)
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"desktop/src/window.ts"}`}, "completed", "", nil)
	g.add(model.Call{Name: "edit_file", Arguments: `{"path":"desktop/src/main.ts"}`}, "completed", "", &session.EditSummary{Path: "desktop/src/main.ts", Added: 1, Removed: 1})
	shell(`{"command":"sh build.sh"}`, `{"exit_code":0}`)
	if got := g.text(false); got != "● Edited a file, ran a command, read a file, and more ✓\n├ Searched createWindow(\n├ Read window.ts\n├ Edited main.ts +1/-1\n└ Ran sh build.sh\n" {
		t.Fatal(got)
	}
}
