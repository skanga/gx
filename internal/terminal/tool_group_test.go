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

func TestShellSessionStory(t *testing.T) {
	var g toolGroup
	shell := func(args, result string) { g.add(model.Call{Name: "shell", Arguments: args}, "completed", result, nil) }
	shell(`{"command":"API_KEY=PRIVATE sleep 30","session_id":"null"}`, `{"state":"running","session_id":"one"}`)
	if got := g.text(false); got != "● Still running sleep\n" {
		t.Fatal(got)
	}
	for _, unused := range []string{"null", `""`} {
		shell(`{"action":"interact","session_id":"one","command":`+unused+`}`, `{"state":"running","session_id":"one"}`)
	}
	shell(`{"request":{"action":"stop","session_id":"one","command":"null"}}`, `{"state":"stopped","session_id":"one","signal":15}`)
	for _, collapsed := range []bool{true, false} {
		if got := g.text(collapsed); got != "● Stopped sleep · 4 calls ✓\n" {
			t.Fatal(got)
		}
	}
	g = toolGroup{programs: g.programs}
	shell(`{"command":"sh ./script/test.sh arg","yield_time_ms":0}`, `{"state":"running","session_id":"two"}`)
	shell(`{"action":"interact","session_id":"two","chars":"value"}`, `{"state":"completed","exit_code":0,"session_id":"two"}`)
	if got := g.text(false); got != "● Ran sh test.sh · 2 calls ✓\n" {
		t.Fatal(got)
	}
}

func TestRepeatedShellCommandOutcomes(t *testing.T) {
	call := model.Call{Name: "shell", Arguments: `{"command":"sh test.sh"}`}
	var g toolGroup
	bad := `{"exit_code":1,"output":"running 4 tests\n FAIL  quits on click\nError: Test timed out."}`
	good := `{"exit_code":0,"output":"passed"}`
	for range 3 {
		g.add(call, "completed", bad, nil)
	}
	if got := g.text(false); got != "● Ran sh test.sh ×3 · FAIL quits on click ✗\n" {
		t.Fatal(got)
	}
	g.add(call, "completed", good, nil)
	for _, collapsed := range []bool{false, true} {
		if got := g.text(collapsed); got != "● Ran sh test.sh ×4 · passed on the 4th run ✓\n" {
			t.Fatal(got)
		}
	}
	g = toolGroup{}
	g.add(model.Call{Name: "shell", Arguments: `{"command":"other"}`}, "completed", bad, nil)
	g.add(call, "completed", bad, nil)
	g.add(call, "completed", good, nil)
	if g.header(false) != "● Ran commands ✗\n" {
		t.Fatal(g.text(false))
	}
	g = toolGroup{}
	g.add(call, "denied", "declined", nil)
	g.add(call, "completed", good, nil)
	g.add(call, "completed", good, nil)
	if len(g.rows) != 2 || g.rows[1] != "Ran sh test.sh ×2" {
		t.Fatal(g.text(false))
	}
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"one"}`}, "completed", "", nil)
	g.add(call, "completed", good, nil)
	if len(g.rows) != 4 {
		t.Fatal(g.text(false))
	}
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 112: "112th"} {
		if ordinalRun(n) != want {
			t.Fatal(n, ordinalRun(n))
		}
	}
}
