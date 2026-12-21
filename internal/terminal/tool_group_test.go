package terminal

import (
	"gx/internal/model"
	"gx/internal/session"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCollapsedToolStory(t *testing.T) {
	var g toolGroup
	g.add(model.Call{Name: "shell"}, "", "completed", `{"exit_code":0}`, nil)
	g.add(model.Call{Name: "shell"}, "", "completed", `{"exit_code":1}`, nil)
	if got := g.header(true); got != "● Ran commands ✗\n" {
		t.Fatal(got)
	}
	g = toolGroup{}
	g.add(model.Call{Name: "read_file"}, "", "completed", "source", nil)
	g.add(model.Call{Name: "shell"}, "", "completed", `{"exit_code":0}`, nil)
	g.add(model.Call{Name: "edit_file"}, "", "completed", "patch", &session.EditSummary{Added: 1, Removed: 1})
	g.add(model.Call{Name: "search"}, "", "completed", "found", nil)
	if got := g.header(true); got != "● Edited a file +1 -1, ran a command, read a file, and more ✓\n" {
		t.Fatal(got)
	}
}

func TestExpandedBuildStory(t *testing.T) {
	var g toolGroup
	shell := func(args, result string) {
		g.add(model.Call{Name: "shell", Arguments: args}, "", "completed", result, nil)
	}
	shell(`{"command":"sh check.sh status"}`, `{"exit_code":0}`)
	shell(`{"command":"sh check.sh remote"}`, `{"exit_code":0}`)
	shell(`{"command":"sh build.sh"}`, `{"exit_code":1,"output":"Expected 1 arguments, but got 3.\n"}`)
	if got := g.text(false); got != "● Ran commands ✗\n├ Ran sh check.sh · 2 calls\n└ Exited 1 sh build.sh · Expected 1 arguments, but got 3.\n" {
		t.Fatal(got)
	}
	g = toolGroup{}
	g.add(model.Call{Name: "grep_files", Arguments: `{"pattern":"createWindow("}`}, "", "completed", "", nil)
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"desktop/src/window.ts"}`}, "", "completed", "", nil)
	g.add(model.Call{Name: "edit_file", Arguments: `{"path":"desktop/src/main.ts"}`}, "", "completed", "", &session.EditSummary{Path: "desktop/src/main.ts", Added: 1, Removed: 1})
	shell(`{"command":"sh build.sh"}`, `{"exit_code":0}`)
	if got := g.text(false); got != "● Edited a file, ran a command, read a file, and more ✓\n├ Searched createWindow(\n├ Read window.ts\n├ Edited main.ts +1/-1\n└ Ran sh build.sh\n" {
		t.Fatal(got)
	}
}

func TestShellSessionStory(t *testing.T) {
	var g toolGroup
	shell := func(args, result string) {
		g.add(model.Call{Name: "shell", Arguments: args}, "", "completed", result, nil)
	}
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
		g.add(call, "", "completed", bad, nil)
	}
	if got := g.text(false); got != "● Ran sh test.sh ×3 · FAIL quits on click ✗\n" {
		t.Fatal(got)
	}
	g.add(call, "", "completed", good, nil)
	for _, collapsed := range []bool{false, true} {
		if got := g.text(collapsed); got != "● Ran sh test.sh ×4 · passed on the 4th run ✓\n" {
			t.Fatal(got)
		}
	}
	g = toolGroup{}
	g.add(model.Call{Name: "shell", Arguments: `{"command":"other"}`}, "", "completed", bad, nil)
	g.add(call, "", "completed", bad, nil)
	g.add(call, "", "completed", good, nil)
	if g.header(false) != "● Ran commands ✓ · 1 failed\n" {
		t.Fatal(g.text(false))
	}
	g = toolGroup{}
	g.add(call, "", "denied", "declined", nil)
	g.add(call, "", "completed", good, nil)
	g.add(call, "", "completed", good, nil)
	if len(g.rows) != 2 || g.rows[1] != "Ran sh test.sh ×2" {
		t.Fatal(g.text(false))
	}
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"one"}`}, "", "completed", "", nil)
	g.add(call, "", "completed", good, nil)
	if len(g.rows) != 4 {
		t.Fatal(g.text(false))
	}
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 112: "112th"} {
		if ordinalRun(n) != want {
			t.Fatal(n, ordinalRun(n))
		}
	}
}

func TestFileStoryLinkChecksCurrentTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix terminal links")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(dir, "real #%.md")
	if err := os.WriteFile(note, []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := storyFileLink("alias.md", note); !strings.Contains(got, "real%20%23%25.md") || !strings.HasSuffix(got, "alias.md"+closeBlockLink) {
		t.Fatal(got)
	}
	for _, name := range []string{"alias.command", "README"} {
		if got := storyFileLink(name, note); got != name {
			t.Fatal(got)
		}
	}
	if err := os.Chmod(note, 0700); err != nil {
		t.Fatal(err)
	}
	if got := storyFileLink("alias.md", note); got != "alias.md" {
		t.Fatal(got)
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	if got := storyFileLink("alias.md", note); got != "alias.md" {
		t.Fatal(got)
	}
	dest := filepath.Join(dir, "other.md")
	if err := os.WriteFile(dest, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dest, note); err != nil {
		t.Fatal(err)
	}
	if got := storyFileLink("alias.md", note); got != "alias.md" {
		t.Fatal(got)
	}
}

func TestInterleavedEditsOfFilesWithSameName(t *testing.T) {
	var g toolGroup
	edit := model.Call{Name: "edit_file", Arguments: `{"path":"alias/main.ts"}`}
	stats := &session.EditSummary{Added: 2, Removed: 1}
	g.add(edit, "/first/main.ts", "completed", "", stats)
	g.add(edit, "/other/main.ts", "completed", "", stats)
	edit.Arguments = `{"path":"/first/main.ts"}`
	g.add(edit, "/first/main.ts", "completed", "", stats)
	if got := g.text(false); got != "● Edited files\n├ Edited main.ts +4/-2 · 2 edits\n└ Edited main.ts +2/-1\n" {
		t.Fatal(got)
	}
}

func TestExplorationPatternsAndFolders(t *testing.T) {
	var g toolGroup
	add := func(name, args string) { g.add(model.Call{Name: name, Arguments: args}, "", "completed", "", nil) }
	add("grep_files", `{"pattern":"createWindow","path":"desktop/src"}`)
	add("grep_files", `{"pattern":"createWindow","path":"desktop"}`)
	add("glob_files", `{"pattern":"*.ts","path":"desktop"}`)
	if got := g.text(false); got != "● Searched\n├ Searched createWindow in src, desktop\n└ Matched *.ts\n" {
		t.Fatal(got)
	}
	add("grep_files", `{"pattern":"BrowserWindow","path":"desktop/src"}`)
	if got := g.exploration["grep_files"].text(26); got != "Searched +1, BrowserWindow" {
		t.Fatal(got)
	}
	add("grep_files", `{"pattern":"createWindow","path":"desktop/src"}`)
	if got := g.exploration["grep_files"].text(80); got != "Searched BrowserWindow, createWindow" {
		t.Fatal(got)
	}
}

func TestToolboxFailureInMixedGroup(t *testing.T) {
	var g toolGroup
	call := model.Call{Name: "toolbox", Arguments: `{"open":"format","kind":"tool"}`}
	g.add(call, "", "completed", "<skill_content name=\"format\">", nil)
	g.add(model.Call{Name: "mcp_example_format"}, "", "error", "Invalid input", nil)
	if got := g.text(false); got != "● Opened a tool\n├ Opened format\n└ Couldn't use Example to format\n" {
		t.Fatal(got)
	}
	if got := g.text(true); got != "● Opened a tool · 1 failed\n" {
		t.Fatal(got)
	}
	g.add(call, "", "completed", "", nil)
	if got := g.text(true); got != "● Opened tools\n" {
		t.Fatal(got)
	}
}

func TestDeniedToolboxCallsPreserveReason(t *testing.T) {
	var g toolGroup
	open := model.Call{Name: "toolbox", Arguments: `{"open":"format","kind":"tool"}`}
	g.add(open, "", "denied", "approval declined", nil)
	if got := g.text(true); !strings.Contains(got, "Denied format") {
		t.Fatal(got)
	}
	g.add(model.Call{Name: "mcp_example_format"}, "", "cancelled", "", nil)
	if got := g.header(true); got != "● 1 denied · 1 cancelled\n" {
		t.Fatal(got)
	}
	g.add(open, "", "completed", "", nil)
	if got := g.header(true); got != "● Opened a tool · 1 denied · 1 cancelled\n" {
		t.Fatal(got)
	}
}

func TestRepeatedMCPCallsKeepTheirFirstRow(t *testing.T) {
	var g toolGroup
	slack := model.Call{Name: "mcp_slack_read_thread", MCPServer: "slack", MCPTool: "read_thread"}
	notes := model.Call{Name: "mcp_notes_read_thread", MCPServer: "notes", MCPTool: "read_thread"}
	g.add(slack, "", "completed", "", nil)
	g.add(notes, "", "completed", "", nil)
	g.add(slack, "", "error", "rate limited", nil)
	for i := 0; i < 3; i++ {
		g.add(slack, "", "completed", "", nil)
	}
	want := "● Used MCP tools\n├ Used Slack to read thread ×4\n├ Used Notes to read thread\n└ Couldn't use Slack to read thread\n"
	if got := g.text(false); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCancellationNoticesFollowMixedToolRows(t *testing.T) {
	var g toolGroup
	shell := model.Call{Name: "shell", Arguments: `{"command":"sleep 30"}`}
	echo := model.Call{Name: "mcp_fixture_echo"}
	g.add(shell, "", "cancelled", "context canceled", nil)
	g.add(echo, "", "cancelled", "context canceled", nil)
	g.add(shell, "", "cancelled", "context canceled", nil)

	const notices = "\n\n▪ Cancelled · What can gx do differently?\n\n▪ Cancelled using Fixture to echo · What can gx do differently?\n\n▪ Cancelled · What can gx do differently?\n"
	for _, collapsed := range []bool{false, true} {
		got := g.text(collapsed)
		if !strings.HasSuffix(got, notices) {
			t.Errorf("collapsed=%t: %q", collapsed, got)
		}
	}
}

func TestLateSearchSuccessAfterInterrupt(t *testing.T) {
	var out strings.Builder
	term := &Terminal{raw: true, Out: &out, fd: ^uintptr(0)}
	call := model.Call{Name: "grep_files", Arguments: `{"pattern":"needle"}`}
	term.observeTool(call, "", "started", "", nil, true)
	if term.progress.phase != "Searching needle" {
		t.Fatal(term.progress.phase)
	}
	term.acknowledgeToolInterrupt()
	if !strings.Contains(out.String(), "What can gx do differently?") {
		t.Fatal(out.String())
	}
	term.observeTool(call, "", "completed", "match", nil, true)
	term.acknowledgeToolInterrupt()
	got := out.String()
	if strings.Count(got, "What can gx do differently?") != 1 || !strings.Contains(got, "Searched needle") || strings.Contains(got, "Cancelled") {
		t.Fatal(got)
	}
}

func TestShellInterruptBeforeWorkerExit(t *testing.T) {
	var out strings.Builder
	term := &Terminal{raw: true, Out: &out, fd: ^uintptr(0)}
	call := model.Call{Name: "shell", Arguments: `{"command":"sleep 60"}`}
	term.observeTool(call, "", "started", "", nil, true)
	term.acknowledgeToolInterrupt()
	if !strings.Contains(out.String(), cancelledCommandNotice) {
		t.Fatal(out.String())
	}
	term.observeTool(call, "", "cancelled", "context canceled", nil, true)
	if got := out.String(); strings.Count(got, cancelledCommandNotice) != 1 || !strings.Contains(got, "Cancelled sleep") {
		t.Fatal(got)
	}
}

func TestUnappliedChangesKeepSeparateRows(t *testing.T) {
	var g toolGroup
	c := model.Call{Name: "edit_file", Arguments: `{"path":"src/main.go"}`}
	edit := &session.EditSummary{Path: "src/main.go", Added: 1}
	g.add(c, "", "completed", "", edit)
	g.add(c, "", "denied", "Permission denied by user", nil)
	g.add(c, "", "cancelled", "", nil)
	g.add(c, "", "completed", "", edit)
	got := g.text(false)
	for _, want := range []string{"Edited main.go +2 · 2 edits", "Denied edit main.go", "Cancelled edit main.go"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	var denied toolGroup
	denied.add(model.Call{Name: "write_file", Arguments: c.Arguments}, "", "denied", "", nil)
	if got := denied.text(true); got != "● Denied write main.go\n" {
		t.Fatal(got)
	}
}

func TestUnsuccessfulExplorationRows(t *testing.T) {
	var g toolGroup
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"a.zig"}`}, "", "completed", "", nil)
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"src/b.zig"}`}, "", "denied", "", nil)
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"src/c.zig"}`}, "", "cancelled", "", nil)
	g.add(model.Call{Name: "grep_files", Arguments: `{"pattern":"foo"}`}, "", "completed", "", nil)
	g.add(model.Call{Name: "grep_files", Arguments: `{"pattern":"bar"}`}, "", "denied", "", nil)
	g.add(model.Call{Name: "glob_files", Arguments: `{"pattern":"**/*.go"}`}, "", "error", "invalid pattern", nil)
	want := "● Read a file, searched · 2 denied · 1 cancelled\n├ Read a.zig\n├ Denied read b.zig\n├ Cancelled read c.zig\n├ Searched foo\n├ Denied search bar\n└ Couldn't match **/*.go · invalid pattern\n"
	if got := g.text(false); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := g.text(true); got != "● Read a file, searched · 1 failed · 2 denied · 1 cancelled\n" {
		t.Fatal(got)
	}
}

func TestFileFailureRows(t *testing.T) {
	for _, tc := range []struct{ name, args, reason, want string }{
		{"read_file", `{"path":"dir/gone.md"}`, "open gone.md: no such file or directory", "Couldn't read gone.md · Path not found: dir/gone.md"},
		{"grep_files", `{"pattern":"keyword"}`, "invalid directory", "Couldn't search keyword · invalid directory"},
		{"write_file", `{"path":"src/main.go"}`, "disk full", "Couldn't write main.go · disk full"},
		{"edit_file", `{"path":"src/main.go"}`, "no match", "Couldn't edit main.go · no match"},
		{"read_file", `{}`, "missing path", "Couldn't run read_file · missing path"},
	} {
		var g toolGroup
		g.add(model.Call{Name: tc.name, Arguments: tc.args}, "", "error", tc.reason, nil)
		for _, collapsed := range []bool{true, false} {
			if got := g.text(collapsed); got != "● "+tc.want+"\n" {
				t.Errorf("got %q want %q", got, tc.want)
			}
		}
	}
}

func TestToolHeaderResize(t *testing.T) {
	var g toolGroup
	for _, path := range []string{"a.zig", "b.zig", "a.zig", "c.zig"} {
		g.add(model.Call{Name: "read_file", Arguments: `{"path":"` + path + `"}`}, "", "completed", "", nil)
	}
	for _, pattern := range []string{"retry", "backoff"} {
		g.add(model.Call{Name: "grep_files", Arguments: `{"pattern":"` + pattern + `"}`}, "", "completed", "", nil)
	}
	g.add(model.Call{Name: "shell", Arguments: `{"command":"go test"}`}, "", "completed", `{"exit_code":0}`, nil)
	wide, render := g.layout(false)
	if !strings.HasPrefix(wide, "● Read files, searched, ran a command ✓\n├ Read b.zig, a.zig, c.zig\n") {
		t.Fatal(wide)
	}
	if got := render(28); !strings.HasPrefix(got, "● Read files, searched …\n") {
		t.Fatal(got)
	}
	if got := render(22); !strings.Contains(got, "├ Read +2, c.zig\n") {
		t.Fatal(got)
	}
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"new.zig"}`}, "", "completed", "", nil)
	if got := render(100); got != wide {
		t.Fatalf("resize changed saved group: %s", got)
	}
}

func TestToolHeaderPreservesOutcomes(t *testing.T) {
	var g toolGroup
	for _, path := range []string{"a", "b"} {
		g.add(model.Call{Name: "read_file", Arguments: `{"path":"` + path + `"}`}, "", "completed", "", nil)
	}
	g.add(model.Call{Name: "shell", Arguments: `{"command":"false"}`}, "", "completed", `{"exit_code":1}`, nil)
	_, render := g.layout(false)
	if got := render(27); !strings.HasPrefix(got, "● Read files … · 1 failed\n") {
		t.Fatal(got)
	}
	var denied toolGroup
	denied.add(model.Call{Name: "read_file", Arguments: `{"path":"資料資料資料資料資料資料.txt"}`}, "", "completed", "", nil)
	denied.add(model.Call{Name: "read_file", Arguments: `{"path":"private"}`}, "", "denied", "", nil)
	_, render = denied.layout(true)
	if got := render(25); !strings.HasSuffix(got, "… · 1 denied\n") || blockWidth(strings.TrimSpace(got)) > 25 {
		t.Fatal(got)
	}
}

func TestToolHeaderHiddenCommand(t *testing.T) {
	var g toolGroup
	for _, kind := range []string{"read_file", "mcp_demo_check", "grep_files"} {
		for _, name := range []string{"alpha", "beta"} {
			g.add(model.Call{Name: kind, Arguments: `{"pattern":"` + name + `","path":"` + name + `"}`}, "", "completed", "", nil)
		}
	}
	g.add(model.Call{Name: "shell", Arguments: `{"command":"false"}`}, "", "completed", `{"exit_code":1}`, nil)
	got := g.header(false)
	if !strings.HasSuffix(got, ", and more · 1 failed\n") || strings.Contains(got, "✗") {
		t.Fatal(got)
	}
}

func TestCollapsedHeaderClipsLongFile(t *testing.T) {
	var g toolGroup
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"src/long, named file.go"}`}, "", "completed", "", nil)
	wide, render := g.layout(true)
	if got := render(18); got != "● Read src/long, …\n" || render(80) != wide {
		t.Fatalf("narrow %q, wide %q", got, wide)
	}
}

func TestCommandFailureCounts(t *testing.T) {
	const bad = `{"exit_code":1}`
	const good = `{"exit_code":0}`
	for _, tc := range []struct{ name, status, result, want string }{
		{"success", "completed", good, "● Ran commands ✓ · 1 failed"},
		{"failure", "completed", bad, "● Ran commands ✗ · 2 failed"},
		{"running", "completed", `{"state":"running","session_id":"next"}`, "● Ran commands ✗ · 1 failed"},
		{"refused", "invalid", `{"error":{"code":"invalid_shell_request","executed":false,"problems":["invalid"]}}`, "● Ran sh a.sh ✗ · 1 failed"},
		{"denied", "denied", "Permission denied by user", "● Ran sh a.sh ✗ · 1 denied"},
		{"cancelled", "cancelled", "context canceled", "● Ran sh a.sh ✗ · 1 cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var g toolGroup
			g.add(model.Call{Name: "shell", Arguments: `{"command":"sh a.sh"}`}, "", "completed", bad, nil)
			g.add(model.Call{Name: "shell", Arguments: `{"command":"sh b.sh"}`}, "", tc.status, tc.result, nil)
			if got := g.header(false); got != tc.want+"\n" {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if tc.name == "refused" && !strings.HasSuffix(g.header(true), " · 2 failed\n") {
				t.Fatal(g.header(true))
			}
		})
	}
}

func TestCommandFailureCountAfterRetry(t *testing.T) {
	var g toolGroup
	for _, command := range []string{"first", "second", "second"} {
		g.add(model.Call{Name: "shell", Arguments: `{"command":"` + command + `"}`}, "", "completed", `{"exit_code":1}`, nil)
	}
	if got := g.header(false); got != "● Ran commands ✗ · 2 failed\n" {
		t.Fatal(got)
	}
	g.add(model.Call{Name: "shell", Arguments: `{"command":"second"}`}, "", "completed", `{"exit_code":0}`, nil)
	if got := g.header(false); got != "● Ran commands ✓ · 1 failed\n" {
		t.Fatal(got)
	}
}

func TestCorrectedShellRequestThenFailedRetry(t *testing.T) {
	var g toolGroup
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"test.sh"}`}, "", "completed", "", nil)
	call := model.Call{Name: "shell", Arguments: `{"command":"sh test.sh"}`}
	for range 2 {
		g.add(call, "", "invalid", `{"error":{"code":"invalid_shell_request","executed":false,"problems":["invalid"]}}`, nil)
	}
	g.add(call, "", "completed", `{"exit_code":0}`, nil)
	if got := g.header(true); got != "● Ran a command, read a file ✓\n" {
		t.Fatal(got)
	}
	g.add(call, "", "completed", `{"exit_code":1}`, nil)
	if got := g.header(false); got != "● Ran commands, read a file ✗\n" {
		t.Fatal(got)
	}
}

func TestSuccessfulCommandSteps(t *testing.T) {
	var g toolGroup
	add := func(cmd string) {
		g.add(model.Call{Name: "shell", Arguments: `{"command":"` + cmd + `"}`}, "", "completed", `{"exit_code":0}`, nil)
	}
	for _, cmd := range []string{"cd . && printf FIRST", "cd /workspace/nested && pwd", "printf THIRD"} {
		add(cmd)
	}
	if got := g.text(false); got != "● Ran pwd, printf · 3 calls ✓\n" {
		t.Fatal(got)
	}
	g = toolGroup{}
	for _, cmd := range []string{"git status", "git diff", "ls", "cat notes.md", "rg retry", "sed -n 1p notes.md", "wc -l notes.md", "git status", "git diff", "git rev-parse HEAD", "head -5 notes.md", "git log -1"} {
		add(cmd)
	}
	_, render := g.layout(false)
	for width, want := range map[int]string{80: "● Ran +7, git rev-parse, head, git log · 12 calls ✓", 40: "● Ran +8, head, git log · 12 calls ✓", 30: "● Ran +9, git log · 12 calls ✓"} {
		if got := render(width); got != want+"\n" {
			t.Errorf("%d: %q", width, got)
		}
	}
}

func TestCommandBatchAcrossReadPreservesFailure(t *testing.T) {
	var g toolGroup
	add := func(cmd, result string) {
		g.add(model.Call{Name: "shell", Arguments: `{"command":"` + cmd + `"}`}, "", "completed", result, nil)
	}
	const good = `{"exit_code":0}`
	for _, command := range []string{"grep -n x a.log", "sed -n 1,9p a.log", "grep -n y b.ts"} {
		add(command, good)
	}
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"b.ts"}`}, "", "completed", "source", nil)
	add("sed -n 2p c.ts; grep -c z c.ts", good)
	add("sed -n 3p d.ts; grep -c z d.ts", `{"exit_code":1}`)
	if got := g.text(false); !strings.Contains(got, "├ Ran sed, grep · 4 calls\n├ Read b.ts\n└ Exited 1 sed, grep") {
		t.Fatal(got)
	}
}

func TestCommandWorkspacePrefixDoesNotChangeRetryIdentity(t *testing.T) {
	g := toolGroup{workspaceRoot: "/repo"}
	run := func(cmd string) {
		g.add(model.Call{Name: "shell", Arguments: `{"command":"` + cmd + `"}`}, "", "completed", `{"exit_code":0}`, nil)
	}
	run("cat /repo/file")
	if got := g.text(false); got != "● Ran cat ./file ✓\n" {
		t.Fatal(got)
	}
	run("cat ./file")
	if got := g.text(false); got != "● Ran cat · 2 calls ✓\n" {
		t.Fatal(got)
	}
}

func TestShellPollTurn(t *testing.T) {
	const running = `{"state":"running","session_id":"shell-1"}`
	launch := model.Call{Name: "shell", Arguments: `{"command":"sleep 30","yield_time_ms":0}`}
	check := model.Call{Name: "shell", Arguments: `{"action":"interact","session_id":"shell-1","yield_time_ms":10}`}
	var out strings.Builder
	term := Terminal{raw: true, Out: &out}
	term.display.width, term.display.height = 100, 30
	term.observeTool(launch, "", "completed", running, nil, true)
	assertRow := func(want string) {
		t.Helper()
		if got := term.display.entries[0].shown; got != "● "+want+"\n" {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	assertRow("Still running sleep")
	term.observeTool(check, "", "started", "", nil, true)
	assertRow("Waiting for sleep · 2 calls")
	term.observeTool(check, "", "completed", running, nil, true)
	assertRow("Waiting for sleep · 2 calls")
	term.print("The command is still running.\n")
	term.finishToolTurn()
	assertRow("Waited for sleep · 2 calls")
	term.observeTool(check, "", "completed", running, nil, true)
	term.observeTool(check, "", "completed", `{"state":"completed","exit_code":0}`, nil, true)
	term.finishToolTurn()
	if got := term.display.entries[2].shown; got != "● Ran sleep · 2 calls ✓\n" {
		t.Fatal(got)
	}
	assertRow("Waited for sleep · 2 calls")
}

func TestFileRetrySummary(t *testing.T) {
	for _, name := range []string{"edit_file", "write_file", "read_file"} {
		var g toolGroup
		call := model.Call{Name: name, Arguments: `{"path":"src/main.go"}`}
		g.add(call, "", "error", "not found", nil)
		g.add(call, "", "invalid", "try again", nil)
		call.Arguments = `{"path":"src/main.go","old_string":"a","new_string":"b"}`
		g.add(call, "", "completed", "ok", nil)
		if len(g.rows) != 1 || !strings.HasSuffix(g.rows[0], " · 3rd try") || g.failedCalls != 0 || g.endingFailures != 0 {
			t.Errorf("%s: %s", name, g.text(false))
		}
	}
	for _, next := range []model.Call{
		{Name: "edit_file", Arguments: `{"path":"tests/main.go"}`},
		{Name: "write_file", Arguments: `{"path":"src/main.go"}`},
	} {
		var g toolGroup
		g.add(model.Call{Name: "edit_file", Arguments: `{"path":"src/main.go"}`}, "", "error", "no match", nil)
		g.add(next, "", "completed", "ok", nil)
		if !strings.Contains(g.text(false), "Couldn't edit main.go") || strings.Contains(g.text(false), "2nd try") {
			t.Fatal(g.text(false))
		}
	}
}

func TestMixedFileChanges(t *testing.T) {
	var g toolGroup
	call := model.Call{Name: "write_file", Arguments: `{"path":"src/main.go"}`}
	g.add(call, "", "completed", "", &session.EditSummary{Added: 4})
	call.Name = "edit_file"
	g.add(call, "", "error", "no match", nil)
	g.add(call, "", "completed", "", &session.EditSummary{Added: 1, Removed: 2})
	if got := g.text(false); got != "● Edited main.go +5/-2 · 2 changes\n" {
		t.Fatal(got)
	}
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"other.go"}`}, "", "completed", "", nil)
	if got := g.header(false); got != "● Edited a file, read a file\n" {
		t.Fatal(got)
	}
}

func TestRunningFileChangePreview(t *testing.T) {
	var out strings.Builder
	term := Terminal{raw: true, Out: &out}
	call := model.Call{Name: "edit_file", Arguments: `{"path":"src/main.go"}`}
	term.group.add(call, "", "completed", "", &session.EditSummary{Added: 3, Removed: 2})
	term.observeTool(call, "", "started", "", nil, true)
	if !strings.Contains(out.String(), "Editing main.go +3/-2 · 2 edits") {
		t.Fatalf("%q", out.String())
	}
	if got := term.group.text(false); got != "● Edited main.go +3/-2\n" {
		t.Fatalf("%q", got)
	}
}

func TestRunningExplorationPreview(t *testing.T) {
	for _, tc := range []struct{ tool, first, next, want string }{
		{"read_file", `{"path":"src/a.go"}`, `{"path":"src/b.go"}`, "Reading a.go, b.go"},
		{"read_file", `{"path":"src/a.go"}`, `{"path":"src/a.go","start_line":21}`, "Reading a.go · 2 parts"},
		{"grep_files", `{"pattern":"retry"}`, `{"pat`, "Searching retry"},
		{"grep_files", `{"pattern":"retry"}`, `{"pattern":"wait"}`, "Searching retry, wait"},
		{"glob_files", `{"pattern":"*.go"}`, `{"pattern":"*.zig"}`, "Matching *.go, *.zig"},
	} {
		var out strings.Builder
		term := Terminal{raw: true, Out: &out}
		term.group.add(model.Call{Name: tc.tool, Arguments: tc.first}, "", "completed", "", nil)
		before := term.group.text(false)
		call := model.Call{Name: tc.tool, Arguments: tc.next}
		term.observeTool(call, "", "started", "", nil, true)
		if !term.group.previewingRow || !strings.Contains(out.String(), tc.want) {
			t.Errorf("want %q in %q", tc.want, out.String())
		}
		term.observeTool(call, "", "deferred", "", nil, true)
		if term.group.text(false) != before || term.group.exploration[tc.tool].calls != 1 {
			t.Error("preview changed completed exploration", tc)
		}
	}
}

func TestCancelledReadRestoresCompletedNames(t *testing.T) {
	var out strings.Builder
	term := Terminal{raw: true, Out: &out}
	for _, name := range []string{"a.go", "b.go"} {
		term.group.add(model.Call{Name: "read_file", Arguments: `{"path":"` + name + `"}`}, "", "completed", "", nil)
	}
	call := model.Call{Name: "read_file", Arguments: `{"path":"a.go"}`}
	term.observeTool(call, "", "started", "", nil, true)
	if !strings.Contains(out.String(), "Reading b.go, a.go") {
		t.Fatal(out.String())
	}
	term.observeTool(call, "", "cancelled", "", nil, true)
	if got := term.group.text(false); !strings.Contains(got, "Read a.go, b.go\n└ Cancelled read a.go") {
		t.Fatal(got)
	}
	if got := term.group.exploration["read_file"].text(80); got != "Read a.go, b.go" {
		t.Fatal(got)
	}
}
