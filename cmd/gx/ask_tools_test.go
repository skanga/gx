package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/syntax"
)

func TestEditRowKeepsCountsWhenClipped(t *testing.T) {
	g := askToolGroup{calls: []askToolRow{
		{key: "notes", kind: "edit", label: "Wrote very-long-release-note-file-name.md", status: "completed", added: 143, count: 1, writes: 1},
		{key: "projection", kind: "edit", label: "Edited tool_group_projection.zig", status: "completed", removed: 27, count: 1},
		{key: "projection", kind: "edit", label: "Edited tool_group_projection.zig", status: "completed", added: 12, removed: 3, count: 1},
	}}
	want := "● Edited files\n├ Wrote very-long-release-note-fil… +143\n└ Edited tool_group_p… +12/-30 · 2 edits"
	if got := g.text(40, false, false); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	colored := g.text(40, false, true)
	if askPlainText.Replace(colored) != want || !strings.Contains(colored, askAddedStyle+"+12"+askResetStyle+"/"+askRemovedStyle+"-30"+askResetStyle) {
		t.Fatal(colored)
	}
	if got := fitAskToolGroup(g.text(40, true, false), 40, 1); got != "● Edited files +155 -30" {
		t.Fatal(got)
	}
}

func TestMixedToolHeaderOrdersWork(t *testing.T) {
	var g askToolGroup
	add := func(kind, key string) {
		g.calls = append(g.calls, askToolRow{kind: kind, key: key, label: key, status: "completed", count: 1})
	}
	check := func(want string) {
		t.Helper()
		header, _, _ := strings.Cut(g.text(100, false, false), "\n")
		if header != "● "+want {
			t.Fatalf("got %q, want %q", header, want)
		}
	}
	add("search", "pattern")
	add("read", "a")
	add("read", "a")
	add("command", "test")
	check("Ran a command, read a file, searched ✓")
	add("read", "b")
	check("Read files, ran a command, searched ✓")
	add("edit", "a")
	add("edit", "a")
	check("Edited a file, read files, ran a command, and more ✓")
	add("edit", "b")
	check("Edited files, read files, ran a command, and more ✓")
	header, _, _ := strings.Cut(g.text(30, false, false), "\n")
	if header != "● Edited files, read files …" {
		t.Fatal(header)
	}
	add("search", "another pattern")
	check("Edited files, read files, searched, and more")
}

func TestSavedOutputGroupKeepsDistinctSources(t *testing.T) {
	g := askToolGroup{calls: []askToolRow{
		{kind: "output read", key: "one", source: "SKILL.md", status: "completed", count: 1},
		{kind: "output read", key: "two", source: "SKILL.md", status: "completed", count: 1},
		{kind: "output read", key: "three", source: "rules.md", status: "started", count: 1},
	}}
	if got := g.text(80, false, false); got != "● Reading more output from SKILL.md, SKILL.md, rules.md" {
		t.Fatal(got)
	}
	g.calls[2].status = "error"
	g.calls[2].label = "Couldn't read more output"
	if got := g.text(80, false, false); !strings.HasSuffix(got, "\n├ Read more output from SKILL.md, SKILL.md\n└ Couldn't read more output") {
		t.Fatal(got)
	}
}

func TestAskWebSearchTarget(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{}`, "web"},
		{`{"query":""}`, ""},
		{`{"query":42}`, "web"},
		{`{"query":"release notes","allowed_domains":["one","two",1,"four"],"blocked_domains":["five"]}`, "release notes | allowed: one, two, ? +1 | blocked: five"},
		{`{"query":"docs","allowed_domains":["` + strings.Repeat("界", 25) + `"]}`, "docs | allowed: " + strings.Repeat("界", 22) + "..."},
	} {
		if got := askWebSearchTarget(tc.raw); got != tc.want {
			t.Errorf("target = %q, want %q", got, tc.want)
		}
	}
}

func TestAskSubagentTarget(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"action":"message","agent":"helper","message":" Check\tmy\n tests "}`, "· Check my tests"},
		{`{"request":"{\"action\":\"message\",\"agent\":\"helper\",\"message\":\"hi\"}"}`, "· hi"},
		{`{"action":"message","agent":"helper","message":"a b"}`, "· a b"},
		{`{"action":"status","agent":"helper","message":"ignore"}`, ""},
		{`{"action":"message","agent":"helper","message":"` + strings.Repeat(" ", 16384) + `beyond"}`, ""},
	} {
		if got := askSubagentTarget(tc.raw); got != tc.want {
			t.Errorf("target = %q, want %q", got, tc.want)
		}
	}
}

func TestAskShellCommandTarget(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator) + "workspace"
	for _, tc := range []struct{ command, want string }{
		{"cd . &&\n  go test", "go test"},
		{"cd . &&", "cd . &&"},
		{"cd . &&\rgo test", "cd . && go test"},
		{"echo 'cd . && pwd'", "echo 'cd . && pwd'"},
		{"\r\n\tprintf first\r\n    printf  second\r\t\n", "printf first printf  second"},
		{"cd " + root + " && echo " + root + "/src", "cd . && echo ./src"},
		{"echo " + root + "-other prefix" + root, "echo " + root + "-other prefix" + root},
		{"cat <<'EOF'\n日本語\nEOF", "cat <<'EOF' 日本語 EOF"},
		{"printf \a", `printf \x07`},
		{strings.Repeat("a", 115) + "☃tail", strings.Repeat("a", 115) + "..."},
	} {
		if got := escapeDisplayText(askCommandTarget(tc.command, root), false, 120); got != tc.want {
			t.Errorf("project %q = %q, want %q", tc.command, got, tc.want)
		}
	}
}

func TestToolboxSkillWithDiscoveryWarning(t *testing.T) {
	term := askTerminal{out: io.Discard}
	term.header("fixture", "", false, false, false, syntax.Palette{})
	call := model.Call{Name: "toolbox", Arguments: `{"open":"workflow"}`}
	term.tool(call, "workflow", "started", "", nil)
	term.tool(call, "workflow", "completed", "<skill_discovery_warning details=\"context_notice\" />\n<skill_content name=\"workflow\">instructions</skill_content>", nil)
	if len(term.group.calls) != 1 || term.group.calls[0].kind != "skill open" {
		t.Fatalf("tool rows: %+v", term.group.calls)
	}
}

func TestAskToolRecordShellFailure(t *testing.T) {
	n := 7
	for _, tc := range []struct {
		status, body, category, code string
		process                      *model.CommandResult
	}{
		{"denied", "", "rejected", "rejected", nil},
		{"error", "", "command_failed", "termination_indeterminate", &model.CommandResult{Indeterminate: true, TimedOut: true}},
		{"error", "", "command_failed", "output_incomplete", &model.CommandResult{OutputIncomplete: true, ExitCode: &n}},
		{"error", "", "command_failed", "timeout", &model.CommandResult{TimedOut: true, Signal: &n}},
		{"error", "", "command_failed", "signal", &model.CommandResult{Signal: &n}},
		{"error", "", "command_failed", "nonzero_exit", &model.CommandResult{ExitCode: &n}},
		{"error", `{"error":{"tool":"shell","code":"TerminalEnded"}}`, "tool_failed", "TerminalEnded", nil},
		{"error", `{"error":{"tool":"shell","code":"invalid.code"}}`, "tool_failed", "tool_failed", nil},
	} {
		call := model.Call{Name: "toolbox", Arguments: `{"run":"shell","arguments":{"request":{"action":"stop","session_id":"job"}}}`}
		record := askToolRecord(session.Operation{Call: call, CommandResult: tc.process, Status: tc.status, Result: tc.body})
		if record.Name != "shell" || record.Action != "stop" || record.Status != "error" || record.Error == nil || *record.Error != (askShellError{tc.category, tc.code}) || record.CommandResult != tc.process {
			t.Fatal(record)
		}
	}
}

func TestAskToolRecordQuestion(t *testing.T) {
	prefix := strings.Repeat("x", 255)
	for _, tc := range []struct{ args, want string }{
		{`{"questions":"[{\"question\":\" Which path? \"}]"}`, "Which path?"},
		{`{"questions":[{"question":"` + prefix + `é"},false]}`, prefix},
		{`{"questions":[{"question":null}]}`, ""},
		{`{"questions":"invalid"}`, ""},
	} {
		r := askToolRecord(session.Operation{Call: model.Call{Name: "ask_user_question", Arguments: tc.args}})
		if r.Question != tc.want || r.Error != nil {
			t.Fatalf("%s: %+v", tc.args, r)
		}
	}
}

func TestAskToolGroupPermissionOutcomes(t *testing.T) {
	var g askToolGroup
	add := func(kind, status string) {
		g.calls = append(g.calls, askToolRow{kind: kind, key: kind, status: status, label: kind, count: 1})
	}
	header := func(collapsed bool, want string) {
		t.Helper()
		got, _, _ := strings.Cut(g.text(100, collapsed, false), "\n")
		if got != "● "+want {
			t.Fatalf("header %q, want %q", got, want)
		}
	}
	add("mcp", "denied")
	add("command", "cancelled")
	header(false, "1 denied · 1 cancelled")
	add("mcp", "error")
	header(true, "1 call failed · 1 denied · 1 cancelled")
	add("tool open", "completed")
	header(false, "Opened a tool · 1 denied · 1 cancelled")
	add("mcp", "error")
	header(true, "Opened a tool · 1 failed · 1 denied · 1 cancelled")
	header(false, "Opened a tool · 1 denied · 1 cancelled")
}

func TestAskDenialAfterApprovalPrompt(t *testing.T) {
	term := askTerminal{out: io.Discard}
	term.header("fixture", "", false, false, false, syntax.Palette{})
	call := model.Call{Name: "mcp_fixture_echo"}
	term.tool(call, "", "started", "", nil)
	term.finishLine()
	term.tool(call, "", "denied", "User declined this request", nil)
	if got := term.group.text(80, false, false); got != "● Didn't use Fixture to echo · User declined this request" {
		t.Fatal(got)
	}
}
