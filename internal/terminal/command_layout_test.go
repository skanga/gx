package terminal

import (
	"gx/internal/model"
	"strings"
	"testing"
)

func TestCommandReasonReflow(t *testing.T) {
	var g toolGroup
	g.add(model.Call{Name: "shell", Arguments: `{"command":"git add -- a; echo ok; ./check-public-surface.sh; echo done; make; echo ok; git status; echo ok; make test"}`}, "", "completed", `{"exit_code":1,"output":"Tracked personal paths found:\na.zig\nb.zig"}`, nil)
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"notes.md"}`}, "", "completed", "", nil)
	wide, render := g.layout(false)
	for width, want := range map[int]string{
		120: "├ Exited 1 git add, echo, check-public-surface.sh +6 more · Tracked personal paths found",
		80:  "├ Exited 1 git add, echo +7 more · Tracked personal paths found",
		50:  "├ Exited 1 git add +8 more · Tracked personal pat…",
		37:  "├ Exited 1 git add +8 more · Tracked…",
		36:  "├ Exited 1 git add, echo, check-pub…",
		30:  "├ Exited 1 git add, echo, che…",
	} {
		lines := strings.Split(render(width), "\n")
		if lines[1] != want || lines[2] != "└ Read notes.md" {
			t.Errorf("%d got %q, want %q", width, lines, want)
		}
	}
	if render(200) != wide {
		t.Fatal("lost full row")
	}
}

func TestCommandReasonGraphemeReflow(t *testing.T) {
	var g toolGroup
	c := model.Call{Name: "shell", Arguments: `{"command":"sh check.sh paths"}`}
	bad := `{"exit_code":1,"output":"Café 找到的路径:\na.zig\nb.zig"}`
	g.add(c, "", "completed", bad, nil)
	_, render := g.layout(false)
	if render == nil {
		t.Fatal("missing command layout")
	}
	g.add(c, "", "completed", bad, nil)
	if got := render(40); got != "● Exited 1 sh check.sh paths · Café 找…\n" {
		t.Fatal(got)
	}
	if got := render(46); got != "● Exited 1 sh check.sh paths · Café 找到的路径\n" {
		t.Fatal(got)
	}
	_, retry := g.layout(false)
	if got := retry(40); !strings.HasSuffix(got, "… ✗\n") || blockWidth(strings.TrimSpace(got)) > 40 {
		t.Fatal(got)
	}
	g.add(c, "", "completed", `{"exit_code":0}`, nil)
	if strings.Contains(g.text(false), "Cafe") {
		t.Fatal("stale reason after success")
	}
}

func TestCommandRetryNoteReflow(t *testing.T) {
	c := model.Call{Name: "shell", Arguments: `{"command":"sh long-project-verification-test-script.sh --verbose"}`}
	var g toolGroup
	g.add(c, "", "completed", `{"exit_code":1,"output":"FAIL flaky check"}`, nil)
	g.add(c, "", "completed", `{"exit_code":0}`, nil)
	single, render := g.layout(false)
	if render == nil {
		t.Fatal("retry row cannot reflow")
	}
	if got := render(72); !strings.HasSuffix(got, "… ×2 · passed on the 2nd run ✓\n") || blockWidth(strings.TrimSpace(got)) != 72 {
		t.Fatal(got)
	}
	if got := render(32); got != clipCommandText(strings.TrimSpace(single), 32)+"\n" {
		t.Fatal(got)
	}
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"main.ts"}`}, "", "completed", "", nil)
	wide, group := g.layout(false)
	if group == nil {
		t.Fatal("grouped retry row cannot reflow")
	}
	rows := strings.Split(group(72), "\n")
	if !strings.HasSuffix(rows[1], "… ×2 · passed on the 2nd run") || blockWidth(rows[1]) != 72 || rows[2] != "└ Read main.ts" {
		t.Fatal(rows)
	}
	if group(140) != wide || render(140) != single {
		t.Fatal("resize lost original command or result")
	}
}

func TestCommandPollNoteReflow(t *testing.T) {
	var g toolGroup
	g.add(model.Call{Name: "shell", Arguments: `{"command":"sh long-project-verification-test-script.sh"}`}, "", "completed", `{"state":"running","session_id":"shell-1"}`, nil)
	check := model.Call{Name: "shell", Arguments: `{"action":"interact","session_id":"shell-1"}`}
	g.add(check, "", "completed", `{"state":"running","session_id":"shell-1","quiet_notice":"No output"}`, nil)
	_, waiting := g.layout(false)
	g.finishChecks()
	_, waited := g.layout(false)
	for prefix, render := range map[string]func(int) string{"Waiting for": waiting, "Waited for": waited} {
		if render == nil {
			t.Fatal("missing poll layout")
		}
		got := render(36)
		if !strings.HasPrefix(got, "● "+prefix) || !strings.HasSuffix(got, "… · 2 calls\n  No output\n") {
			t.Fatal(got)
		}
	}
	g.add(check, "", "completed", `{"state":"completed","exit_code":0}`, nil)
	_, done := g.layout(false)
	if got := done(36); !strings.HasSuffix(got, "… · 3 calls ✓\n") {
		t.Fatal(got)
	}
}
