package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/filelock"
	"gx/internal/model"
	"gx/internal/profile"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func prep(t *testing.T, w *Workspace, tool string, args map[string]string) *Action {
	t.Helper()
	b, _ := json.Marshal(args)
	a, e := w.Prepare(context.Background(), model.Call{Name: tool, Arguments: string(b)})
	if e != nil {
		t.Fatal(e)
	}
	return a
}
func testWorkspace(t *testing.T) *Workspace {
	t.Helper()
	w, e := Open(t.TempDir(), filepath.Join(t.TempDir(), "codex-auth.json"))
	if e != nil {
		t.Fatal(e)
	}
	return w
}
func put(t *testing.T, w *Workspace, path, s string) {
	t.Helper()
	p := filepath.Join(w.Root, path)
	if e := os.MkdirAll(filepath.Dir(p), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(s), 0644); e != nil {
		t.Fatal(e)
	}
}

// Ports the canonical path and automatic file admission cases from fx file-tool-paths.test.ts.
func TestExactEdit(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "src/code", "user changes\nbug\n")
	a := prep(t, w, "edit_file", map[string]string{"path": "src/code", "old_string": "bug", "new_string": "fixed"})
	if !a.Routine || a.Edit.Before != "user changes\nbug\n" || a.Edit.After != "user changes\nfixed\n" {
		t.Fatal(a)
	}
	put(t, w, "src/code", "new user edit\n")
	if _, e := a.Execute(context.Background()); e == nil {
		t.Fatal("stale approval applied")
	}
	p, _ := os.ReadFile(filepath.Join(w.Root, "src/code"))
	if string(p) != "new user edit\n" {
		t.Fatal(string(p))
	}
}
func TestToolsUseNestedLaunchDirectory(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	nested := filepath.Join(repo, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	w, err := OpenConfigured(repo, filepath.Join(storage, "auth.json"), storage, nested, profile.DirectoryLaunch{})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{repo, nested} {
		if err := os.WriteFile(filepath.Join(dir, "example"), []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	edit := prep(t, w, "edit_file", map[string]string{"path": "example", "old_string": "original", "new_string": "updated"})
	if _, err := edit.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{repo: "original", nested: "updated"} {
		got, err := os.ReadFile(filepath.Join(dir, "example"))
		if err != nil || string(got) != want {
			t.Fatalf("file in %s: %q, %v", dir, got, err)
		}
	}
	shell := prep(t, w, "shell", map[string]string{"command": "pwd"})
	want, err := filepath.EvalSymlinks(nested)
	if err != nil || shell.Target != want {
		t.Fatalf("shell cwd = %q, want %q (%v)", shell.Target, want, err)
	}
}

func TestNestedInstructions(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "AGENTS.md", "root rule")
	put(t, w, "a/AGENTS.md", "alpha rule")
	put(t, w, "b/AGENTS.md", "beta rule")
	a := prep(t, w, "write_file", map[string]string{"path": "a/deeper/file", "content": "hello"})
	if !strings.Contains(a.Instructions, "alpha rule") || !strings.Contains(a.Instructions, "root rule") || strings.Contains(a.Instructions, "beta rule") {
		t.Fatal(a.Instructions)
	}
	if !a.Edit.Created {
		t.Fatal(a.Edit)
	}
	if _, e := a.Execute(context.Background()); e != nil {
		t.Fatal(e)
	}
	if _, e := a.Execute(context.Background()); e == nil {
		t.Fatal("repeated creation succeeded")
	}
}
func TestInstructionsStayInPrimaryWorkspace(t *testing.T) {
	w, extra := testWorkspace(t), testWorkspace(t)
	w.AdditionalDirectories = []string{extra.Root}
	put(t, w, "src/AGENTS.md", "primary rules")
	put(t, extra, "src/AGENTS.md", "additional rules")

	external := filepath.Join(extra.Root, "src", "example.go")
	got, err := w.Instructions(external)
	if err != nil || got != "" {
		t.Fatalf("additional file rules = %q, %v", got, err)
	}
	var uris []string
	for _, root := range []string{w.Root, extra.Root} {
		path := filepath.ToSlash(filepath.Join(root, "src", "example.go"))
		uri := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(path, "/")}
		uris = append(uris, uri.String())
	}
	got, err = w.ResourceInstructions(uris)
	if err != nil || !strings.Contains(got, "primary rules") || strings.Contains(got, "additional rules") {
		t.Fatalf("editor attachment rules = %q, %v", got, err)
	}
}

func TestRoutine(t *testing.T) {
	w := testWorkspace(t)
	for _, tc := range []struct {
		s    string
		want bool
	}{{"pwd", true}, {"git status --short --branch", runtime.GOOS != "windows"}, {"git reset --hard", false}, {"git status; echo side-effect", false}, {"go test ./...", false}} {
		a := prep(t, w, "shell", map[string]string{"command": tc.s})
		if a.Routine != tc.want {
			t.Errorf("%s: %v", tc.s, a.Routine)
		}
	}
	for _, p := range []string{".git/hooks/pre-commit", ".ssh/config", ".bashrc"} {
		if prep(t, w, "write_file", map[string]string{"path": p, "content": "test"}).Routine {
			t.Fatal(p)
		}
	}
}
func TestShellCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	w := testWorkspace(t)
	a := prep(t, w, "shell", map[string]string{"command": "(echo ready > ready; sleep 0.5; echo stale > orphan) & wait"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := a.Execute(ctx); done <- err }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(w.Root, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shell did not stop")
	}
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(w.Root, "orphan")); !os.IsNotExist(err) {
		t.Fatal("child survived cancellation", err)
	}
}

func TestDiscoveryAndRead(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "src/a.txt", "test\nneedle text\n")
	put(t, w, ".git/private", "needle secret")
	for _, tc := range []struct {
		name string
		args map[string]string
		want string
	}{
		{"list_files", map[string]string{}, "src/a.txt\n"},
		{"search", map[string]string{"query": "needle", "path": ""}, "src/a.txt:2: needle text\n"},
		{"read_file", map[string]string{"path": "src/a.txt"}, "<path>src/a.txt</path>\n<content>\n1\ttest\n2\tneedle text\n</content>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := prep(t, w, tc.name, tc.args)
			got, err := a.Execute(context.Background())
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestSymlinkChangedAfterApproval(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "local/a", "same")
	outside := testWorkspace(t)
	put(t, outside, "a", "same")
	alias := filepath.Join(w.Root, "alias")
	if err := os.Symlink(filepath.Join(w.Root, "local"), alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	a := prep(t, w, "write_file", map[string]string{"path": "alias/a", "content": "replacement"})
	if !a.Routine || a.Edit.Path != "local/a" {
		t.Fatal(a)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside.Root, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Execute(context.Background()); err == nil {
		t.Fatal("approved retargeted symlink")
	}
	if _, err := w.Prepare(context.Background(), model.Call{Name: "write_file", Arguments: `{"path":"alias/a","content":"replacement"}`}); err == nil {
		t.Fatal("relative alias escaped the workspace")
	}
	data, err := os.ReadFile(filepath.Join(outside.Root, "a"))
	if err != nil || string(data) != "same" {
		t.Fatal(string(data), err)
	}
}

// From auto-mode-reliability.test.ts: direct reads execute without resolving a
// user-controlled PATH, and an action containing shell syntax needs review.
func TestDirectCommandAvoidsShadowedExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	w := testWorkspace(t)
	put(t, w, "shadow/ls", "#!/bin/sh\nprintf wrong")
	if err := os.Chmod(filepath.Join(w.Root, "shadow", "ls"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(w.Root, "shadow"))
	put(t, w, "correct-file", "contents")
	a := prep(t, w, "shell", map[string]string{"command": "ls correct-file"})
	result, err := a.Execute(context.Background())
	if err != nil || !a.Routine || !strings.Contains(result, "correct") {
		t.Fatal(result, err)
	}
	for _, command := range []string{"cat file", "head -n 1 file", "wc -l file", "cat file; pwd", "cat file > copy", "git status\npwd", "cat $(pwd)", "git -c core.fsmonitor=extra status"} {
		if prep(t, w, "shell", map[string]string{"command": command}).Routine {
			t.Errorf("review was bypassed for %q", command)
		}
	}
}

func TestExternalRulesAndAliases(t *testing.T) {
	w := testWorkspace(t)
	outside := testWorkspace(t)
	put(t, outside, "existing", "before")
	put(t, outside, "AGENTS.md", "external instruction")
	put(t, w, "AGENTS.md", "only in workspace")
	put(t, outside, "child/note", "")
	for _, tc := range []struct {
		name, path string
		routine    bool
	}{{"read_file", "existing", true}, {"write_file", "new", true}, {"write_file", "existing", false}, {"write_file", ".profile", false}} {
		args := map[string]string{"path": filepath.Join(outside.Root, tc.path)}
		if tc.name == "write_file" {
			args["content"] = "done"
		}
		a := prep(t, w, tc.name, args)
		if a.Routine != tc.routine || a.Instructions != "" {
			t.Fatal(tc, a)
		}
	}
	if err := os.Symlink(filepath.Join(outside.Root, "child"), filepath.Join(w.Root, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	a := prep(t, w, "write_file", map[string]string{"path": "alias/../existing", "content": "changed"})
	if !a.Routine || a.Target != filepath.Join(w.Root, "existing") {
		t.Fatal(a)
	}
	put(t, w, "nested/file", "")
	if err := os.Symlink(filepath.Join(outside.Root, "AGENTS.md"), filepath.Join(w.Root, "nested", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if ins, err := w.Instructions("nested/deep/new"); err != nil || strings.Contains(ins, "external instruction") || !strings.Contains(ins, "symlinked rule file") {
		t.Fatal(ins, err)
	}
}

func TestRoutineReadForms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	w := testWorkspace(t)
	for _, command := range []string{"pwd -P", "ls -la", "ls 'with space'", "git status 2>&1", "git diff --stat", "git log -n 5", "cat", "wc -l", "head -n 5", "tail -n 20", "printf 'hello\\n'", "grep -F literal"} {
		if !prep(t, w, "shell", map[string]string{"command": command}).Routine {
			t.Errorf("expected routine: %s", command)
		}
	}
	for _, command := range []string{"git status 2 >&1", "git status \\2>&1", "git log --ext-diff", "git diff --textconv", "tail -f", "ls --format=verbose", "cat credentials", "printf '%b' data", "git status \n2>&1"} {
		if prep(t, w, "shell", map[string]string{"command": command}).Routine {
			t.Errorf("unexpected routine: %s", command)
		}
	}
}

func TestRepositoryTestAndBuildAdmission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX runner")
	}
	if _, err := os.Stat("/usr/bin/npm"); err != nil {
		t.Skip("system npm unavailable")
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	w := testWorkspace(t)
	for _, command := range []string{"npm test", "npm run build", "npm run lint"} {
		if prep(t, w, "shell", map[string]string{"command": command}).Routine {
			t.Fatalf("no project manifest: %s", command)
		}
	}
	put(t, w, "package.json", `{"scripts":{"test":"node -e \"console.log('SYSTEM_NPM_TEST_RAN')\""}}`)
	for _, command := range []string{"npm test", "npm run build", "npm run lint", "npm test 2>&1"} {
		if !prep(t, w, "shell", map[string]string{"command": command}).Routine {
			t.Fatal(command)
		}
	}
	run := prep(t, w, "shell", map[string]string{"command": "npm test"})
	result, err := run.Execute(context.Background())
	if err != nil || !strings.Contains(result, "SYSTEM_NPM_TEST_RAN") || !strings.Contains(result, `"exit_code":0`) {
		t.Fatal(result, err)
	}
	for _, command := range []string{"npm test --global", "npm run publish", "npm install", "npm ci", "npm test && npm run build", "npm test '&&' npm run build", "./node_modules/.bin/npm test", "go test ./...", "git fetch"} {
		if prep(t, w, "shell", map[string]string{"command": command}).Routine {
			t.Fatal(command)
		}
	}
	put(t, w, "shadow/npm", "#!/bin/sh\nexit 1")
	if err := os.Chmod(filepath.Join(w.Root, "shadow", "npm"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(w.Root, "shadow")+":/usr/bin:/bin")
	if prep(t, w, "shell", map[string]string{"command": "npm test"}).Routine {
		t.Fatal("shadowed package manager bypassed review")
	}
}

func TestPrivateAuthFileExcluded(t *testing.T) {
	root := t.TempDir()
	auth := filepath.Join(root, "state", "codex-auth.json")
	w, err := Open(root, auth)
	if err != nil {
		t.Fatal(err)
	}
	put(t, w, "state/codex-auth.json", "private-token-fixture")
	put(t, w, "examples/codex-auth.json", "ordinary-token-fixture")
	put(t, w, "state/slack/installation.json", "private-token-fixture")
	put(t, w, "state/google-revocations.json", "private-token-fixture")
	put(t, w, "state/google-auth.json", "private-token-fixture")
	put(t, w, "state/gemini-api-key", "private-token-fixture")
	for _, tc := range []struct {
		name string
		args map[string]string
	}{
		{"read_file", map[string]string{"path": "state/google-revocations.json"}},
		{"read_file", map[string]string{"path": "state/google-auth.json"}},
		{"read_file", map[string]string{"path": "state/gemini-api-key"}},
		{"read_file", map[string]string{"path": "state/slack/installation.json"}}, {"read_file", map[string]string{"path": auth}}, {"search", map[string]string{"path": auth, "query": "token"}}, {"write_file", map[string]string{"path": auth, "content": "overwrite"}}, {"edit_file", map[string]string{"path": auth, "old_string": "private", "new_string": "x"}}} {
		raw, _ := json.Marshal(tc.args)
		a, err := w.Prepare(context.Background(), model.Call{Name: tc.name, Arguments: string(raw)})
		if err == nil || a != nil || strings.Contains(err.Error(), "private-token-fixture") {
			t.Fatalf("%s: %#v %v", tc.name, a, err)
		}
	}
	if err := os.Link(auth, filepath.Join(root, "alias")); err != nil {
		t.Skip("hard links unavailable")
	}
	if got, err := prep(t, w, "search", map[string]string{"query": "token"}).Execute(context.Background()); err != nil || strings.Contains(got, "private-token-fixture") || !strings.Contains(got, "ordinary-token-fixture") {
		t.Fatal(got, err)
	}
	if got, err := prep(t, w, "list_files", map[string]string{}).Execute(context.Background()); err != nil || strings.Contains(got, "alias") || strings.Contains(got, "state/codex-auth.json") {
		t.Fatal(got, err)
	}
	if err := os.Symlink(auth, filepath.Join(root, "AGENTS.md")); err != nil {
		t.Skip("symlink unavailable")
	}
	if s, err := w.Instructions("."); err == nil || strings.Contains(s, "private-token-fixture") {
		t.Fatal(s, err)
	}
}
func TestShellOmitsConnectionKeys(t *testing.T) {
	t.Setenv("GX_API_KEY", "gx-connection-token")
	t.Setenv("OPENAI_API_KEY", "openai-connection-token")
	w := testWorkspace(t)
	command := "printf '%s/%s' \"$GX_API_KEY\" \"$OPENAI_API_KEY\""
	if runtime.GOOS == "windows" {
		command = "set"
	}
	got, err := prep(t, w, "shell", map[string]string{"command": command}).Execute(context.Background())
	if err != nil || strings.Contains(got, "connection-token") {
		t.Fatal("shell inherited connection keys", err)
	}
}

func TestShellIdentifiesAgent(t *testing.T) {
	t.Setenv("AI_AGENT", "outer-agent")
	w := testWorkspace(t)
	command := "printenv AI_AGENT"
	if runtime.GOOS == "windows" {
		command = "echo %AI_AGENT%"
	}
	got, err := prep(t, w, "shell", map[string]string{"command": command}).Execute(context.Background())
	if err != nil || !strings.Contains(got, "gx") || strings.Contains(got, "outer-agent") {
		t.Fatalf("shell agent identity: %q, %v", got, err)
	}
}

func TestConcurrentEditsRequireFreshPreviews(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "file", strings.Repeat("previous line\n", 100000))
	const writers = 12
	start := make(chan struct{})
	results := make(chan error, writers)
	for i := 0; i < writers; i++ {
		other, err := Open(w.Root, filepath.Join(t.TempDir(), "codex-auth.json"))
		if err != nil {
			t.Fatal(err)
		}
		a := prep(t, other, "write_file", map[string]string{"path": "file", "content": fmt.Sprint(i)})
		go func() { <-start; _, err := a.Execute(context.Background()); results <- err }()
	}
	close(start)
	successes := 0
	for i := 0; i < writers; i++ {
		err := <-results
		if err == nil {
			successes++
			continue
		}
		if !strings.Contains(err.Error(), "changed after preview") {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("%d edits used the same preimage", successes)
	}
}

func TestCancellationWhileWaitingForEditLock(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "blocked", "before")
	a := prep(t, w, "write_file", map[string]string{"path": "blocked", "content": "after"})
	lock, err := filelock.ForPath(context.Background(), a.Target)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := a.Execute(ctx); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
	got, err := os.ReadFile(a.Target)
	if err != nil || string(got) != "before" {
		t.Fatal(string(got), err)
	}
}

func TestProjectInstructionLimits(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "AGENTS.md", "root guidance\nsecond line")
	put(t, w, "src/AGENTS.md", "closest")
	if err := w.ContextLimits.Set("project_instructions_total_bytes=32"); err != nil {
		t.Fatal(err)
	}
	text, err := w.Instructions("src")
	if err != nil || strings.Contains(text, "root guidance") || !strings.Contains(text, "closest") || !strings.Contains(text, `omitted_count="1"`) {
		t.Fatalf("%s %v", text, err)
	}
	if err = w.ContextLimits.Set("project_instructions_total_bytes=off"); err != nil {
		t.Fatal(err)
	}
	if err = w.ContextLimits.Set("project_instruction_file_bytes=3"); err != nil {
		t.Fatal(err)
	}
	put(t, w, "AGENTS.md", "ééé")
	text, err = w.Instructions(".")
	if err != nil || !strings.Contains(text, "\né\n") || !strings.Contains(text, `observed_bytes="6"`) {
		t.Fatalf("%s %v", text, err)
	}
	for _, invalid := range []string{"unknown=4", "project_instruction_file_bytes=-1", "project_instruction_file_bytes", "=42"} {
		if err = w.ContextLimits.Set(invalid); err == nil {
			t.Fatal(invalid)
		}
	}
}

func TestShellRunDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sleep")
	}
	w := testWorkspace(t)
	put(t, w, "subdir/input", "")
	ctx := context.Background()
	a, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: `{"request":{"action":"run","cwd":"subdir","command":"sleep 3 && touch finished","timeout_ms":50}}`})
	if err != nil {
		t.Fatal(err)
	}
	if a.Target != filepath.Join(w.Root, "subdir") {
		t.Fatal(a.Target)
	}
	if _, err := a.Execute(ctx); err != context.DeadlineExceeded {
		t.Fatalf("deadline: %v", err)
	}
	if _, err := os.Stat(filepath.Join(a.Target, "finished")); !os.IsNotExist(err) {
		t.Fatalf("command completed: %v", err)
	}
}

func TestShellRunRepair(t *testing.T) {
	w := testWorkspace(t)
	a, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: `{"command":"pwd","timeout_ms":"100"}`})
	if a != nil || err == nil {
		t.Fatal("accepted malformed request")
	}
	var report struct {
		Error struct {
			Code     string
			Executed *bool
			Retry    json.RawMessage `json:"retry_with"`
		}
	}
	if json.Unmarshal([]byte(err.Error()), &report) != nil || report.Error.Code != "invalid_shell_request" || report.Error.Executed == nil || *report.Error.Executed {
		t.Fatal(err)
	}
	run, err := ParseShellRun(string(report.Error.Retry))
	if err != nil || run.Command != "pwd" || run.Timeout != 100*time.Millisecond {
		t.Fatal(run, err)
	}
	for _, args := range []string{`{"request":{"command":"pwd"},"command":"ls"}`, `{"command":"pwd","timeout_ms":0}`, `{"command":"pwd","timeout_ms":99999999999999999999}`} {
		if _, err := ParseShellRun(args); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
}

func TestImageReadAdmission(t *testing.T) {
	w := testWorkspace(t)
	for _, tc := range []struct{ name, data, notice string }{
		{"oversized.gif", "GIF89a\x41\x1f\x01\x00", "exceeds 8000 pixels per side"},
		{"truncated", "\x89PNG\r\n\x1a\n", "dimensions could not be verified"},
		{"edge.gif", "GIF89a\x40\x1f\x01\x00", "image attached"},
	} {
		put(t, w, tc.name, tc.data)
		a := prep(t, w, "read_file", map[string]string{"path": tc.name})
		text, err := a.Execute(context.Background())
		if err != nil || !strings.Contains(text, tc.notice) {
			t.Fatal(text, err)
		}
		attached := tc.notice == "image attached"
		if (a.ReadImage != nil) != attached || a.FullFileView != attached {
			t.Fatal(tc.name, a.ReadImage, a.FullFileView)
		}
	}
}

func TestUndoMissingPathsAndChangedTargets(t *testing.T) {
	w := testWorkspace(t)
	target := filepath.Join(w.Root, "target")
	restore := model.Edit{Before: "previous"}
	created := model.Edit{Created: true}
	ctx := context.Background()
	if err := w.UndoEdit(ctx, target, created); err != nil {
		t.Fatal(err)
	}
	if err := w.UndoEdit(ctx, target, restore); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "previous" {
		t.Fatal(string(data), err)
	}
	put(t, w, "target", "later contents")
	if err := w.UndoEdit(ctx, target, restore); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "previous" {
		t.Fatal(string(data), err)
	}
	if err := w.UndoEdit(ctx, filepath.Join(w.Root, "vanished", "target"), restore); err == nil {
		t.Fatal("missing parent recreated")
	}
	if err := os.Mkdir(filepath.Join(w.Root, "empty-dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := w.UndoEdit(ctx, filepath.Join(w.Root, "empty-dir"), created); err == nil {
		t.Fatal("removed directory")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(outside, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, target); err != nil {
		t.Skip(err)
	}
	if err := w.UndoEdit(ctx, target, restore); err == nil {
		t.Fatal("restored through changed link")
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "external" {
		t.Fatal(string(data), err)
	}
}

func TestFileToolsCannotChangeHookTrust(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	w, err := OpenConfigured(root, filepath.Join(t.TempDir(), "auth.json"), storage, root, profile.DirectoryLaunch{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(storage, profile.HooksTrustFile)
	if err = os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"write_file", "edit_file"} {
		args := map[string]string{"path": path, "content": "new"}
		if tool == "edit_file" {
			args = map[string]string{"path": path, "old_string": "original", "new_string": "new"}
		}
		raw, _ := json.Marshal(args)
		if _, err := w.Prepare(context.Background(), model.Call{Name: tool, Arguments: string(raw)}); err == nil || !strings.Contains(err.Error(), "gx hook trust") {
			t.Fatal(tool, err)
		}
	}
}

func TestApprovedMutationChecksFileAndParentIdentity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(*testing.T, string)
	}{
		{"same content in new file", func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, "file"), filepath.Join(dir, "previous")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "file"), []byte("same"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"same file in new directory", func(t *testing.T, dir string) {
			if err := os.Rename(dir, dir+"-before"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir+"-before", "file"), filepath.Join(dir, "file")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := testWorkspace(t)
			put(t, w, "dir/file", "same")
			change := prep(t, w, "write_file", map[string]string{"path": "dir/file", "content": "edited"})
			dir := filepath.Join(w.Root, "dir")
			tc.replace(t, dir)
			if _, err := change.Execute(context.Background()); !errors.Is(err, errMutationChanged) {
				t.Fatalf("stale approval returned %v", err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "file"))
			if err != nil || string(data) != "same" {
				t.Fatalf("file %q err %v", data, err)
			}
		})
	}
}

func TestNoopWriteKeepsFileIdentity(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "same", "old")
	path := filepath.Join(w.Root, "same")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	action := prep(t, w, "write_file", map[string]string{"path": "same", "content": "old"})
	out, err := action.Execute(context.Background())
	if err != nil || !strings.Contains(out, "already contains") {
		t.Fatalf("%q %v", out, err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("no-op replaced the file: %v", err)
	}
}

func TestInstructionContentBeyondPrefix(t *testing.T) {
	w := testWorkspace(t)
	if err := w.ContextLimits.Set("project_instruction_file_bytes=4"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Root, "src", "draft.png")
	for _, tc := range []struct {
		name, body, content string
		loaded, truncated   bool
	}{
		{"blank", " \t\r\n   ", "", false, false},
		{"late", "        LATE", "", true, true},
		{"nonbreaking space", "\u00a0", "\u00a0", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			put(t, w, "src/AGENTS.md", tc.body)
			loads := 0
			w.AllowInstruction = func(string, os.FileInfo) (bool, error) { loads++; return true, nil }
			rules, markers, err := w.AttachmentRules(nil, []string{path})
			wantLoads := 0
			if tc.loaded {
				wantLoads = 1
			}
			if err != nil || len(rules) != wantLoads || loads != wantLoads || strings.Contains(markers, "truncated") != tc.truncated {
				t.Fatalf("rules=%v loads=%d markers=%q err=%v", rules, loads, markers, err)
			}
			if tc.loaded && (rules[0].Content != tc.content || rules[0].Source.Stamp == 0) {
				t.Fatalf("rule=%+v", rules[0])
			}
		})
	}
}

func TestAttachedRuleLinkUsesOwningFolder(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "docs/shared/rules.md", "shared documentation rule")
	put(t, w, "sibling/rules.md", "sibling rule")
	source := filepath.Join(w.Root, "docs", "AGENTS.md")
	target := filepath.Join(w.Root, "docs", "shared", "rules.md")
	if err := os.Symlink(target, source); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	attached := []string{filepath.Join(w.Root, "docs", "draft.png")}
	rules, notices, err := w.AttachmentRules(nil, attached)
	if err != nil || notices != "" || len(rules) != 1 || rules[0].Content != "shared documentation rule" || rules[0].Source.Path != source {
		t.Fatalf("contained link: %v %q %v", rules, notices, err)
	}
	for _, dest := range []string{filepath.Join(w.Root, "sibling", "rules.md"), filepath.Join(w.Root, "docs", "absent")} {
		if err := os.Remove(source); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dest, source); err != nil {
			t.Fatal(err)
		}
		rules, notices, err = w.AttachmentRules(nil, attached)
		if err != nil || len(rules) != 0 || !strings.Contains(notices, "symlinked rule file") {
			t.Fatalf("unavailable link: %v %q %v", rules, notices, err)
		}
	}
}

func TestEditMatchFailureReportsBoundedContext(t *testing.T) {
	w := testWorkspace(t)
	for _, tc := range []struct{ file, old, lines string }{
		{"a = 1; a = 1\nb = 2\na = 1\n", "a = 1", "found 3 occurrences, on lines 1, 3), provide more context\nLine 1 reads:\na = 1; a = 1\nLines 2-3 read:\nb = 2\na = 1"},
		{"x\nx\nx\nx\nx\nx\nx\n", "x", "found 7 occurrences, on lines 1, 2, 3, 4, 5, ...), provide more context\nLine 1 reads:\nx\nLine 2 reads:\nx\nLine 3 reads:\nx"},
		{"a\nb\n", "\n", "found 2 occurrences, on lines 1, 2), provide more context\nLine 1 reads:\na\nLine 2 reads:\nb"},
		{"a = 1\r\nb = 2\r\na = 1\r\n", "a = 1", "found 2 occurrences, on lines 1, 3), provide more context\nLine 1 reads:\na = 1\nLines 2-3 read:\nb = 2\r\na = 1"},
		{strings.Repeat("a", 2049), "a", "found 2049 occurrences, on line 1), provide more context"},
	} {
		put(t, w, "sample", tc.file)
		args, _ := json.Marshal(map[string]string{"path": "sample", "old_string": tc.old, "new_string": "updated"})
		action, err := w.Prepare(context.Background(), model.Call{Name: "edit_file", Arguments: string(args)})
		var ambiguous *EditMatchFailure
		if action != nil || !errors.As(err, &ambiguous) || strings.Contains(err.Error(), " reads:") {
			t.Fatalf("unexpected preparation result %v, %v", action, err)
		}
		if got := ambiguous.WithLines(); got != "edit_file failed: old_string is not unique ("+tc.lines {
			t.Fatal(got)
		}
	}
}

func TestClosestEditLines(t *testing.T) {
	const file = "import os\n\ndef load(path):\n    with open(path) as f:\n        data = f.read()\n    return data.strip()\n\nTIMEOUT = 30 # secs\n"
	for _, tc := range []struct{ content, old, want string }{
		{file, "def load(path):\n  with open(path) as f:\n    text = f.read()\n  return data.strip()\n", "lines 3-6.\nThey currently read:\ndef load(path):\n    with open(path) as f:\n        data = f.read()\n    return data.strip()"},
		{file, "TIMEOUT = 60", "line 8.\nIt currently reads:\nTIMEOUT = 30 # secs"},
		{"[server]\r\nport = 8080\r\nhost = \"localhost\"\r\n", "port = 8080\nhost = \"localhost\"\n", "lines 2-3.\nThey currently read:\nport = 8080\r\nhost = \"localhost\""},
		{strings.Repeat("a", 4097), strings.Repeat("a", 4096) + "b", ""},
		{strings.Repeat("same\n", 100001), "same\ndifferent", ""},
		{file, "unrelated", ""},
	} {
		want := editNotFound
		if tc.want != "" {
			want = "edit_file failed: old_string not found in file; the closest match is " + tc.want + "\nIf the change is already applied, do not retry this edit."
		}
		if got := closestEditHint(tc.content, tc.old); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestIdenticalAndEmptyEdit(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "empty", "")
	for _, tc := range []struct{ old, replacement, want string }{
		{"same", "same", "edit_file failed: old_string and new_string are identical"},
		{"", "", "edit_file failed: old_string and new_string are identical"},
		{"", "insert", editNotFound},
	} {
		args, _ := json.Marshal(map[string]string{"path": "empty", "old_string": tc.old, "new_string": tc.replacement})
		act, err := w.Prepare(context.Background(), model.Call{Name: "edit_file", Arguments: string(args)})
		if act != nil || err == nil || err.Error() != tc.want {
			t.Fatalf("got %v, %v", act, err)
		}
	}
}

func TestFileMutationPreparationLimits(t *testing.T) {
	w := testWorkspace(t)
	atLimit := strings.Repeat("é", maxFileBytes/2)
	overLimit := atLimit + "!"
	for _, tc := range []struct {
		tool   string
		fields []string
	}{
		{"write_file", []string{"path", "content"}},
		{"edit_file", []string{"path", "old_string", "new_string"}},
	} {
		tool := tc.tool
		for _, field := range tc.fields {
			t.Run(tool+"/"+field, func(t *testing.T) {
				args := map[string]string{"path": "missing/destination"}
				if tool == "write_file" {
					args["content"] = ""
				} else {
					args["old_string"], args["new_string"] = "old", "new"
				}
				args[field] = overLimit
				want := tool + " failed: " + field + " exceeds the 4 MiB preparation limit"
				if field == "path" {
					args[field] = strings.Repeat("p", maxToolPathBytes()+1)
					want = "file mutation preparation failed: path exceeds the preparation limit"
				}
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				action, err := w.Prepare(context.Background(), model.Call{Name: tool, Arguments: string(raw)})
				if action != nil || err == nil || err.Error() != want {
					t.Fatalf("got %v, %v", action, err)
				}
			})
		}
	}
	created := prep(t, w, "write_file", map[string]string{"path": "limit.txt", "content": atLimit})
	if _, err := created.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	edit := prep(t, w, "edit_file", map[string]string{"path": "limit.txt", "old_string": atLimit, "new_string": strings.Repeat("b", maxFileBytes)})
	if _, err := edit.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFileMutationArgumentShapes(t *testing.T) {
	w := testWorkspace(t)
	for _, tc := range []struct{ tool, raw, want string }{
		{"write_file", "{", "write_file arguments must be valid JSON"},
		{"edit_file", "[]", "edit_file arguments must be an object"},
		{"write_file", `{"content":"x"}`, `write_file requires string field "path"`},
		{"write_file", `{"path":"note","content":null}`, `write_file field "content" must be a string`},
		{"edit_file", `{"path":"note","old_string":"x"}`, `edit_file requires string field "new_string"`},
		{"edit_file", `{"path":"note","old_string":2,"new_string":"x"}`, `edit_file field "old_string" must be a string`},
		{"edit_file", `{"path":"note","path":"other","old_string":"a","new_string":"b"}`, "edit_file arguments must be valid JSON"},
	} {
		act, err := w.Prepare(context.Background(), model.Call{Name: tc.tool, Arguments: tc.raw})
		if act != nil || err == nil || err.Error() != tc.want {
			t.Fatalf("%s: %v, %v", tc.raw, act, err)
		}
	}
	for _, call := range []model.Call{
		{Name: "write_file", Arguments: `{"path":"note","content":"before","metadata":{"lines":[1,2]}}`},
		{Name: "edit_file", Arguments: `{"path":"note","old_string":"before","new_string":"after","metadata":true}`},
	} {
		act, err := w.Prepare(context.Background(), call)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = act.Execute(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(w.Root, "note"))
	if err != nil || string(got) != "after" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFileMutationPreimageAndResultLimits(t *testing.T) {
	w := testWorkspace(t)
	text := strings.Repeat("x", maxMutationFileBytes-1) + "1"
	put(t, w, "large", text)
	edit := prep(t, w, "edit_file", map[string]string{"path": "large", "old_string": "1", "new_string": "2"})
	if _, err := edit.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw := `{"path":"large","old_string":"2","new_string":"23"}`
	action, err := w.Prepare(context.Background(), model.Call{Name: "edit_file", Arguments: raw})
	if action != nil || err == nil || !strings.Contains(err.Error(), "edit would make the file larger than the 16 MiB limit") {
		t.Fatalf("oversized edit: %v, %v", action, err)
	}
	reset := prep(t, w, "write_file", map[string]string{"path": "large", "content": "reset"})
	put(t, w, "large", text+"3")
	if _, err = reset.Execute(context.Background()); err == nil {
		t.Fatal("stale approved write replaced oversized file")
	}
	for _, call := range []model.Call{{Name: "edit_file", Arguments: raw}, {Name: "write_file", Arguments: `{"path":"large","content":"new"}`}} {
		action, err = w.Prepare(context.Background(), call)
		if action != nil || err == nil || !strings.Contains(err.Error(), "the file is larger than the 16 MiB limit for edit_file and write_file") {
			t.Fatalf("oversized preimage: %v, %v", action, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(w.Root, "large"))
	if err != nil || string(data) != text+"3" {
		t.Fatal("rejected mutation changed the file", err)
	}
}
