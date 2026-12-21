package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

type turnFunc func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error)

func (f turnFunc) Turn(ctx context.Context, m []model.Message, t []model.Tool, out func(string)) (model.Message, error) {
	return f(ctx, m, t, out)
}

func newTestAgent(t *testing.T, mode string) (*Agent, string) {
	t.Helper()
	w, err := workspace.Open(t.TempDir(), filepath.Join(t.TempDir(), "codex-auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	store := t.TempDir()
	s, err := session.Open(store, w.Root, false)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{Workspace: w, Session: s, Mode: mode, Print: func(string) {}, Confirm: func(context.Context, ApprovalPrompt) (string, error) {
		t.Fatal("unexpected user prompt")
		return "", nil
	}}
	t.Cleanup(func() { a.Session.Close() })
	return a, store
}
func toolCall(id, name string, args map[string]string) model.Call {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return model.Call{ID: id, Name: name, Arguments: string(raw)}
}
func scripted(t *testing.T, calls []model.Call, review func([]model.Message) (model.Message, error)) Provider {
	t.Helper()
	i := 0
	return turnFunc(func(_ context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		if len(tools) == 0 {
			if review == nil {
				t.Fatal("unexpected review")
			}
			return review(history)
		}
		if i >= len(calls) {
			return model.Message{Role: "assistant", Content: "done"}, nil
		}
		c := calls[i]
		i++
		return model.Message{Role: "assistant", Calls: []model.Call{c}}, nil
	})
}
func TestAskShowsDiffAndRejectsStaleApproval(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	target := filepath.Join(a.Workspace.Root, "code")
	if err := os.WriteFile(target, []byte("before\n"), 0644); err != nil {
		t.Fatal(err)
	}
	call := toolCall("edit", "edit_file", map[string]string{"path": "code", "old_string": "before", "new_string": "after"})
	a.Provider = scripted(t, []model.Call{call}, nil)
	prompted := false
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		question := prompt.Text
		prompted = true
		for _, want := range []string{"edit_file", "-before", "+after"} {
			if !strings.Contains(question, want) {
				t.Errorf("preview missing %q: %s", want, question)
			}
		}
		return "yes", os.WriteFile(target, []byte("user edit\n"), 0644)
	}
	if err := a.Run(context.Background(), "edit code"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	ops := a.Session.Operations()
	if err != nil || string(data) != "user edit\n" || !prompted || len(ops) != 1 || ops[0].Status != "error" || ops[0].Edit != nil {
		t.Fatalf("got %q, %v; operations %#v", data, err, ops)
	}
}

func TestUnavailableReviewRequiresUser(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	outside := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(outside, []byte("before"), 0644); err != nil {
		t.Fatal(err)
	}
	call := toolCall("external", "write_file", map[string]string{"path": outside, "content": "after"})
	reviews := 0
	a.Provider = scripted(t, []model.Call{call}, func(_ []model.Message) (model.Message, error) {
		reviews++
		return model.Message{}, errors.New("review service offline")
	})
	target, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}
	prompts := 0
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		s := prompt.Text
		prompts++
		if !strings.Contains(s, "the reviewer refused the request (transport_call_failed). Allow or reject this action yourself.") || strings.Contains(s, "review service offline") || !strings.Contains(s, "Target: "+target) {
			t.Fatal(s)
		}
		return "", nil
	}
	if err := a.Run(context.Background(), "update external file"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "before" || prompts != 1 || reviews != 1 || a.Session.Operations()[0].Status != "denied" {
		t.Fatal(string(data), err, prompts, reviews)
	}
}

func TestUnavailableReviewHoldsOnOneShotAndDelegatedTurns(t *testing.T) {
	for _, surface := range []string{"ask", "interactive"} {
		t.Run(surface, func(t *testing.T) {
			a, _ := newTestAgent(t, "auto")
			path := filepath.Join(t.TempDir(), "proposal")
			if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			call := toolCall("write", "write_file", map[string]string{"path": path, "content": "approved"})
			a.Provider = scripted(t, []model.Call{call}, func([]model.Message) (model.Message, error) {
				return model.Message{}, errors.New("review service offline")
			})
			a.HookSurface = surface
			a.Confirm = func(context.Context, ApprovalPrompt) (string, error) {
				t.Fatal("prompted during unavailable review")
				return "", nil
			}
			if surface == "interactive" {
				a.parentApproval = func(context.Context, *workspace.Action, string) (bool, string, error) {
					t.Fatal("delegated an unavailable review to the parent")
					return false, "", nil
				}
			}
			if err := a.Run(context.Background(), "Write the proposal."); err != nil {
				t.Fatal(err)
			}
			if contents, err := os.ReadFile(path); err != nil || string(contents) != "original" {
				t.Fatalf("file after held write = %q, %v", contents, err)
			}
			for _, m := range a.Session.Messages() {
				if m.Role == "tool" && strings.Contains(m.Content, `"reason":"review_unavailable"`) {
					return
				}
			}
			t.Fatal("missing unavailable-review tool result")
		})
	}
}

func TestNestedInstructionsReachModelBeforeMutation(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	for dir, rule := range map[string]string{"app": "include app-specific note", "lib": "library-only instruction"} {
		p := filepath.Join(a.Workspace.Root, dir)
		if err := os.Mkdir(p, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "AGENTS.md"), []byte(rule), 0644); err != nil {
			t.Fatal(err)
		}
	}
	call := toolCall("first", "write_file", map[string]string{"path": "app/nested/new", "content": "draft"})
	path := filepath.Join(a.Workspace.Root, "app/nested/new")
	turn := 0
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		turn++
		switch turn {
		case 1:
			read := toolCall("read-rules", "read_file", map[string]string{"path": "app/AGENTS.md"})
			return model.Message{Role: "assistant", Calls: []model.Call{read, call}}, nil
		case 2:
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("file exists before instructions reached model", err)
			}
			result := h[len(h)-1]
			if !result.RuntimeNote || h[len(h)-2].ToolCallID != "first" || !strings.Contains(result.Content, "app-specific note") || strings.Contains(result.Content, "library-only instruction") {
				t.Fatalf("%#v", result)
			}
			call = toolCall("revised", "write_file", map[string]string{"path": "app/nested/new", "content": "app-specific note"})
			return model.Message{Role: "assistant", Calls: []model.Call{call}}, nil
		default:
			return model.Message{Role: "assistant", Content: "done"}, nil
		}
	})
	if err := a.Run(context.Background(), "create app file"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "app-specific note" {
		t.Fatal(string(data), err)
	}
}

func TestUncertainRepeatRequiresFreshDecision(t *testing.T) {
	a, store := newTestAgent(t, "full-access")
	first := toolCall("previous", "shell", map[string]string{"command": "pwd"})
	if err := a.Session.Append(model.Message{Role: "assistant", Calls: []model.Call{first}}); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.Start(first, "user approved previous call"); err != nil {
		t.Fatal(err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Session = resumed
	retry := first
	retry.ID = "retry"
	other := toolCall("unrelated", "shell", map[string]string{"command": "exit 0"})
	prior, err := a.Workspace.Prepare(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	a.rememberGrant(permissions.Offer(a.Workspace.Root, prior))
	a.Provider = scripted(t, []model.Call{other, retry}, nil)
	prompts := 0
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		s := prompt.Text
		prompts++
		if !strings.Contains(s, "pwd") || strings.Contains(s, "Type session") {
			t.Fatal(s)
		}
		return "", nil
	}
	if err := a.Run(context.Background(), "check again"); err != nil {
		t.Fatal(err)
	}
	ops := resumed.Operations()
	if len(ops) != 3 || ops[0].Status != "uncertain" || ops[1].Status != "completed" || ops[2].Status != "denied" || prompts != 1 {
		t.Fatal(ops, prompts)
	}
}

func TestFlaggedReviewGetsExactActionAndHolds(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	dir := t.TempDir()
	file := filepath.Join(dir, "profile")
	if err := os.WriteFile(file, []byte("before"), 0644); err != nil {
		t.Fatal(err)
	}
	call := toolCall("hold", "write_file", map[string]string{"path": file, "content": "literal fixture $TOKEN"})
	reviewed := false
	a.Provider = scripted(t, []model.Call{call}, func(h []model.Message) (model.Message, error) {
		reviewed = true
		var proposal struct {
			Request, Target, Diff string
			Call                  model.Call
		}
		if err := json.Unmarshal([]byte(h[len(h)-1].Content), &proposal); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(file)
		if err != nil {
			t.Fatal(err)
		}
		if proposal.Request != "update profile" || proposal.Target != canonical || proposal.Call != call || !strings.Contains(proposal.Diff, "+literal fixture $TOKEN") {
			t.Fatalf("review was %#v", proposal)
		}
		return model.Message{Role: "assistant", Content: `{"allow":false,"reason":"held by reviewer"}`}, nil
	})
	if err := a.Run(context.Background(), "update profile"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	contents, err := os.ReadFile(file)
	if err != nil || string(contents) != "before" || len(ops) != 1 || ops[0].Status != "denied" || !reviewed {
		t.Fatal(ops, string(contents), err)
	}
}

func TestBatchedReadAndEditWaitForNestedInstructions(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	dir := filepath.Join(a.Workspace.Root, "pkg")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("nested policy"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	read := toolCall("read", "read_file", map[string]string{"path": "pkg/file"})
	edit := toolCall("edit", "edit_file", map[string]string{"path": "pkg/file", "old_string": "old", "new_string": "new"})
	turn := 0
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		turn++
		if turn == 1 {
			return model.Message{Role: "assistant", Calls: []model.Call{read, edit}}, nil
		}
		read, held, note := h[len(h)-3], h[len(h)-2], h[len(h)-1]
		if read.ToolCallID != "read" || held.ToolCallID != "edit" || held.Content != session.DeferredForInstructions || !note.RuntimeNote || !strings.Contains(note.Content, "nested policy") {
			t.Fatal(read, held, note)
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	if err := a.Run(context.Background(), "edit package"); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil || string(contents) != "old" {
		t.Fatal(string(contents), err)
	}
}

func TestRepositorySkillDiscoveryAndApprovedLoad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	a, _ := newTestAgent(t, "ask")
	const path = ".gx/skills/review/SKILL.md"
	for index, skillPath := range []string{path, ".agents/skills/other/SKILL.md"} {
		file := filepath.Join(a.Workspace.Root, skillPath)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		description := "Inspect changes"
		if index == 1 {
			description = "Inspect other changes"
		}
		if err := os.WriteFile(file, []byte("---\nname: review\ndescription: "+description+"\n---\nInspect the staged diff."), 0600); err != nil {
			t.Fatal(err)
		}
	}
	approved := false
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		question := prompt.Text
		approved = strings.Contains(question, "skill") && strings.Contains(question, "SKILL.md")
		if approved {
			return "yes", nil
		}
		return "", nil
	}
	turns := 0
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		turns++
		system := history[0].Content
		locations := regexp.MustCompile(`skill:[0-9a-f]{16}:[0-9]+/(review|other)`).FindAllString(system, -1)
		if len(locations) != 2 || strings.Contains(system, path) || !strings.Contains(system, "Inspect changes") || strings.Contains(system, "staged diff") || strings.Contains(system, ".agents/skills/other/SKILL.md") {
			t.Fatal(system)
		}
		if turns == 1 {
			return model.Message{Role: "assistant", Calls: []model.Call{toolCall("load", "skill", map[string]string{"location": locations[1]})}}, nil
		}
		if !approved || !strings.Contains(history[len(history)-1].Content, "Inspect the staged diff.") {
			t.Fatal(history)
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	if err := a.Run(context.Background(), "use the review skill"); err != nil || turns != 2 {
		t.Fatal(err, turns)
	}
}

func TestRememberedWorkspaceApproval(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	root := a.Workspace.Root
	for _, name := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("initial"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "external")
	if err := os.WriteFile(outside, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := []model.Call{
		toolCall("a", "read_file", map[string]string{"path": "one"}),
		toolCall("b", "edit_file", map[string]string{"path": "two", "old_string": "initial", "new_string": "updated"}),
		toolCall("c", "read_file", map[string]string{"path": outside}),
		toolCall("d", "shell", map[string]string{"command": "pwd"}),
	}
	a.Provider = scripted(t, calls, nil)
	prompts := 0
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		question := prompt.Text
		prompts++
		if prompts == 1 {
			if !strings.Contains(question, "read, list, search and edit files under") {
				t.Fatal(question)
			}
			return "session", nil
		}
		return "", nil
	}
	if err := a.Run(context.Background(), "check scope"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 4 || prompts != 3 || len(a.SessionGrants()) != 1 || ops[1].Approval != "Approved session grant" || ops[1].Status != "completed" || ops[2].Status != "denied" || ops[3].Status != "denied" {
		t.Fatalf("%d prompts, operations %+v", prompts, ops)
	}
}

func TestExactShellControlsMatchSubmittedArgumentsForLiveJob(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sleep")
	}
	a, _ := newTestAgent(t, "ask")
	t.Cleanup(a.Workspace.TerminateShellJobs)
	ctx := context.Background()
	start, err := a.Workspace.Prepare(ctx, model.Call{Name: "shell", Arguments: `{"command":"sleep 60","yield_time_ms":1}`})
	if err != nil {
		t.Fatal(err)
	}
	out, err := start.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var job struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(out), &job); err != nil || job.ID == "" {
		t.Fatalf("start returned %q: %v", out, err)
	}
	poll := model.Call{ID: "poll", Name: "shell", Arguments: fmt.Sprintf(`{"session_id":%q,"yield_time_ms":1}`, job.ID)}
	stop := model.Call{ID: "stop", Name: "shell", Arguments: fmt.Sprintf(`{"request":{"action":"stop","session_id":%q}}`, job.ID)}
	for _, tc := range []struct {
		call     model.Call
		decision string
	}{{poll, "allow"}, {stop, "deny"}} {
		action, err := a.Workspace.PrepareShellPermission(ctx, tc.call)
		if err != nil {
			t.Fatal(err)
		}
		key, _ := permissions.ExactActionKey(action)
		change, err := a.Session.PrepareRule(key, "shell", tc.decision)
		if err != nil {
			t.Fatal(err)
		}
		if err := change.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	a.Provider = scripted(t, []model.Call{poll, stop}, nil)
	if err := a.Run(ctx, "Check the job."); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 2 || ops[0].Status != "completed" || ops[1].Status != "denied" || !a.Workspace.RunningShellJobs() {
		t.Fatalf("operations %+v, running %v", ops, a.Workspace.RunningShellJobs())
	}
}

func TestShellGrantMatchesCommandAndDirectory(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	commands := []model.Call{
		toolCall("a", "shell", map[string]string{"command": "pwd"}),
		toolCall("b", "shell", map[string]string{"command": "pwd", "cwd": "."}),
		toolCall("c", "shell", map[string]string{"command": "pwd -P"}),
		toolCall("d", "shell", map[string]string{"command": "pwd", "cwd": t.TempDir()}),
	}
	a.Provider = scripted(t, commands, nil)
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		if len(a.SessionGrants()) == 0 {
			return "session", nil
		}
		return "no", nil
	}
	if err := a.Run(context.Background(), "check shell approvals"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 4 || ops[1].Approval != "Approved session grant" || ops[2].Status != "denied" || ops[3].Status != "denied" {
		t.Fatal(ops)
	}
}

func TestSessionGrantBindsShellProfile(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	plain := toolCall("plain", "shell", map[string]string{"command": "pwd"})
	clean := toolCall("clean", "shell", map[string]string{"command": "pwd", "profile": "clean"})
	user := toolCall("user", "shell", map[string]string{"command": "pwd", "profile": "user"})
	ctx := context.Background()
	cleanAction, err := a.Workspace.Prepare(ctx, clean)
	if err != nil {
		if strings.Contains(err.Error(), "Shell profiles require a supported Unix host.") {
			t.Skip("requires a Unix login shell")
		}
		t.Fatal(err)
	}
	grant := permissions.Offer(a.Workspace.Root, cleanAction)
	if !grant.Allows(cleanAction) || !strings.Contains(grant.String(), "clean profile") {
		t.Fatal(grant)
	}
	for _, call := range []model.Call{plain, user} {
		other, err := a.Workspace.Prepare(ctx, call)
		if err != nil || grant.Allows(other) {
			t.Fatal(call, err)
		}
	}
	workspace.ReloadShellStartup()
	fresh, err := a.Workspace.Prepare(ctx, clean)
	if err != nil || grant.Allows(fresh) {
		t.Fatal("shell approval survived reload", err)
	}

}

func TestConfiguredShellRuleMatchesExactWorkspaceCommand(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	a.Profile = t.TempDir()
	rule, err := permissions.AllowRule("command", "pwd")
	if err != nil {
		t.Fatal(err)
	}
	if err := profile.UpdateRules(a.Profile, a.Workspace.Root, "workspace", func(rules []profile.Rule) []profile.Rule { return append(rules, rule) }); err != nil {
		t.Fatal(err)
	}
	calls := []model.Call{
		toolCall("a", "shell", map[string]string{"command": "pwd"}),
		toolCall("b", "shell", map[string]string{"command": "pwd -P"}),
		toolCall("c", "shell", map[string]string{"command": "pwd", "cwd": t.TempDir()}),
	}
	a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { return "no", nil }
	a.Provider = scripted(t, calls, nil)
	if err := a.Run(context.Background(), "check rules"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 3 || ops[0].Status != "completed" || !strings.Contains(ops[0].Approval, "Configured allow rule") || ops[1].Status != "denied" || ops[2].Status != "denied" {
		t.Fatal(ops)
	}
}

func TestInstallSkillUsesSourceAndSelectorForApproval(t *testing.T) {
	a, store := newTestAgent(t, "ask")
	a.Profile = store
	const settings = `{"permission":{"skill":{"*":"ask","example/pack#lint":"allow"},"install_skill":{"example/pack#blocked":"deny"}}}`
	if err := os.WriteFile(filepath.Join(store, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var grant permissions.Grant
	for _, tc := range []struct {
		selector        string
		allowed, prompt bool
	}{
		{"lint", true, false}, {"format", false, true}, {"blocked", false, false}, {"", false, true},
	} {
		args := map[string]string{"source": "example/pack"}
		if tc.selector != "" {
			args["skill"] = tc.selector
		}
		call := toolCall("install", "install_skill", args)
		act, err := a.Workspace.Prepare(ctx, call)
		if err != nil {
			t.Fatal(err)
		}
		prompt := false
		a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { prompt = true; return "no", nil }
		ok, why, err := a.authorize(ctx, "ask", "", "", "", act, &permissions.Turn{}, true)
		if err != nil || ok != tc.allowed || prompt != tc.prompt {
			t.Fatalf("selector %q: allowed=%v prompted=%v reason=%q err=%v", tc.selector, ok, prompt, why, err)
		}
		if tc.selector == "lint" {
			grant = permissions.Offer(a.Workspace.Root, act)
		}
		if grant.Allows(act) != (tc.selector == "lint") {
			t.Fatalf("grant %q matched wrong selection %q", grant, tc.selector)
		}
	}
}

func TestConfiguredCommandWildcardAdmission(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	a.Profile = t.TempDir()
	rule, err := permissions.AllowRule("command", "pwd -*")
	if err != nil {
		t.Fatal(err)
	}
	if err := profile.EditAllowlist(a.Profile, a.Workspace.LaunchDirectory, a.Workspace.Root, "workspace", "add", rule, ""); err != nil {
		t.Fatal(err)
	}
	calls := []model.Call{
		toolCall("ok", "shell", map[string]string{"command": "pwd -P"}),
		toolCall("chain", "shell", map[string]string{"command": "pwd -P && pwd"}),
		toolCall("external", "shell", map[string]string{"command": "pwd -P", "cwd": t.TempDir()}),
	}
	prompts := 0
	a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { prompts++; return "no", nil }
	a.Provider = scripted(t, calls, nil)
	if err := a.Run(context.Background(), "check wildcard"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 3 || prompts != 2 || ops[0].Status != "completed" || ops[1].Status != "denied" || ops[2].Status != "denied" {
		t.Fatal(prompts, ops)
	}
}

func TestSteeringReplacesInFlightRequestWithinTurn(t *testing.T) {
	a, root := newTestAgent(t, "full-access")
	a.Workspace.MaxAgentSteps = 1
	requests := 0
	a.Provider = turnFunc(func(ctx context.Context, history []model.Message, _ []model.Tool, emit func(string)) (model.Message, error) {
		requests++
		if requests == 1 {
			emit("earlier text")
			if err := a.Session.QueueSteering("use the diagram", []model.Image{{Name: "diagram.png", MediaType: "image/png", Base64: "AA=="}}, ""); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(context.Cause(ctx), session.ErrSteered) {
				t.Fatal("request still running")
			}
			return model.Message{}, ctx.Err()
		}
		last := history[len(history)-1]
		if requests != 2 || last.Role != "user" || !strings.Contains(last.Content, "<user_steering>") || !strings.Contains(last.Content, "use the diagram") || len(last.Images) != 1 || history[len(history)-2].Content != "earlier text" {
			t.Fatal(history)
		}
		return model.Message{Role: "assistant", Content: "revised answer"}, nil
	})
	if err := a.Run(context.Background(), "start here"); err != nil {
		t.Fatal(err)
	}
	d, err := session.Inspect(root, a.Workspace.Root, a.Session.ID(), 0)
	if err != nil || d.Total != 1 || d.History[0].Kind != "assistant" {
		t.Fatal(d, err)
	}
	items := d.History[0].Execution.Steering
	if len(items) != 1 || items[0].Prefix == nil || *items[0].Prefix != "earlier text" || items[0].After != 0 {
		t.Fatal(items)
	}
}

func TestAssistantTextFinishesBeforeToolAndAfterProviderError(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	var output strings.Builder
	a.AssistantText = func(text string) { output.WriteString(text) }
	a.AssistantTextDone = func() { output.WriteString("[end]") }
	a.ToolEvent = func(_ model.Call, _, status, _ string, _ *session.EditSummary) {
		output.WriteString("[" + status + "]")
	}
	broken := errors.New("stream ended")
	calls := 0
	a.Provider = turnFunc(func(_ context.Context, _ []model.Message, _ []model.Tool, emit func(string)) (model.Message, error) {
		calls++
		if calls == 1 {
			emit("Read **this")
			return model.Message{Role: "assistant", Content: "Read **this", Calls: []model.Call{toolCall("list", "list_files", map[string]string{})}}, nil
		}
		emit("Partial **reply")
		return model.Message{}, broken
	})
	if err := a.Run(context.Background(), "List the files"); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	if got := output.String(); got != "Read **this[end][started][completed]Partial **reply[end]" {
		t.Fatal(got)
	}
}

func TestRepeatedOutputLimitEndsTurn(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	n := 0
	a.Provider = turnFunc(func(ctx context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		if n > 0 && (!strings.Contains(history[len(history)-1].Content, "Think less and take one small step now") || !model.RecoveryFrom(ctx).RaiseLimit) {
			t.Fatalf("missing recovery request on attempt %d", n+1)
		}
		n++
		return model.Message{Role: "assistant", OutputCut: &model.OutputCut{}}, model.ErrOutputLimit
	})
	if err := a.Run(context.Background(), "continue"); !errors.Is(err, model.ErrOutputLimit) || n != 3 {
		t.Fatalf("attempts %d, error %v", n, err)
	}
}

func TestTurnPreservesReviewerCautionAcrossModelSteps(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	target := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(id, value string) model.Call {
		return toolCall(id, "write_file", map[string]string{"path": target, "content": value})
	}
	reviews := 0
	review := func([]model.Message) (model.Message, error) {
		reviews++
		if reviews == 1 {
			return model.Message{Content: `{"allow":false,"reason":"Check this change"}`}, nil
		}
		return model.Message{Content: `{"allow":true,"reason":"Approved change"}`}, nil
	}
	a.Provider = scripted(t, []model.Call{write("first", "one"), write("repeat", "one"), write("changed", "two")}, review)
	if err := a.Run(context.Background(), "update"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if reviews != 2 || len(ops) != 3 || ops[0].Status != "denied" || ops[1].Status != "denied" || ops[0].Result != ops[1].Result || ops[2].Status != "completed" {
		t.Fatalf("reviews=%d operations=%#v", reviews, ops)
	}
	var reviewed []string
	for _, msg := range a.Session.Messages() {
		if msg.ReviewFeedback {
			reviewed = append(reviewed, msg.ToolCallID)
		}
	}
	if len(reviewed) != 2 || reviewed[0] != "first" || reviewed[1] != "repeat" {
		t.Fatal("review feedback on unexpected calls", reviewed)
	}
	a.Provider = scripted(t, []model.Call{write("next", "one")}, review)
	if err := a.Run(context.Background(), "reconsider"); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(target)
	if reviews != 3 || err != nil || string(body) != "one" {
		t.Fatal(reviews, string(body), err)
	}
}

func TestExternalDeclineUsesCanonicalTargetAndRequestedChange(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	dir := t.TempDir()
	target := filepath.Join(dir, "outside")
	if err := os.WriteFile(target, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(id, path, value string) model.Call {
		return toolCall(id, "write_file", map[string]string{"path": path, "content": value})
	}
	prompts := 0
	a.Confirm = func(context.Context, ApprovalPrompt) (string, error) {
		prompts++
		if prompts == 1 {
			return "n", nil
		}
		return "y", nil
	}
	a.Provider = scripted(t, []model.Call{write("first", target, "one"), write("alias", dir+string(filepath.Separator)+"."+string(filepath.Separator)+"outside", "one"), write("new", target, "two")}, nil)
	if err := a.Run(context.Background(), "update"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if prompts != 2 || len(ops) != 3 || ops[0].Status != "denied" || ops[1].Status != "denied" || ops[2].Status != "completed" {
		t.Fatal(prompts, ops)
	}
	body, err := os.ReadFile(target)
	if err != nil || string(body) != "two" {
		t.Fatal(string(body), err)
	}
}

func TestPermissionModeChangeDuringApprovalCancelsTool(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	call := toolCall("write", "write_file", map[string]string{"path": "pending.txt", "content": "approved"})
	a.Provider = scripted(t, []model.Call{call}, nil)
	a.Confirm = func(context.Context, ApprovalPrompt) (string, error) {
		return "yes", a.SetPermissionMode("auto")
	}
	if err := a.Run(context.Background(), "write a file"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.Workspace.Root, "pending.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending tool changed the workspace: %v", err)
	}
	if ops := a.Session.Operations(); len(ops) != 1 || ops[0].Status != "cancelled" {
		t.Fatalf("expected cancelled operation, got %#v", ops)
	}
}

func TestFailedEditReadDisclosure(t *testing.T) {
	for _, tc := range []struct {
		mode, policy, old, detail string
		show                      bool
	}{
		{"auto", "", "a = 1", "on lines 1, 3", true},
		{"auto", "deny", "a = 1", "found 2 occurrences", false},
		{"auto", "ask", "timeout = 45", "old_string not found", false},
		{"ask", "", "timeout = 45", "old_string not found", false},
		{"ask", "allow", "timeout = 45", "closest match is line 2", true},
	} {
		t.Run(tc.mode+"-"+tc.policy+"-"+tc.old, func(t *testing.T) {
			a, store := newTestAgent(t, tc.mode)
			a.Profile = store
			path := filepath.Join(a.Workspace.Root, "code")
			const file = "a = 1\ntimeout = 42 # internal comment\na = 1\n"
			if err := os.WriteFile(path, []byte(file), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.policy != "" {
				raw := fmt.Sprintf(`{"permission":{"read":{"code":%q}}}`, tc.policy)
				if err := os.WriteFile(filepath.Join(store, profile.SettingsFile), []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
			}
			call := toolCall("edit", "edit_file", map[string]string{"path": "code", "old_string": tc.old, "new_string": "updated"})
			a.Provider = scripted(t, []model.Call{call}, nil)
			if err := a.Run(context.Background(), "edit the file"); err != nil {
				t.Fatal(err)
			}
			ops := a.Session.Operations()
			if len(ops) != 1 || ops[0].Status != "error" || !strings.Contains(ops[0].Result, tc.detail) || strings.Contains(ops[0].Result, "internal comment") != tc.show {
				t.Fatalf("unexpected operations: %+v", ops)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != file {
				t.Fatalf("file changed after failed edit: %q, %v", data, err)
			}
		})
	}
}

func TestCommandRuleDenialSurvivesInapplicableWildcard(t *testing.T) {
	for _, viaToolbox := range []bool{false, true} {
		a, storage := newTestAgent(t, "ask")
		a.Profile = storage
		cfg := `{"permission":{"run_command":{"echo *":"DeNy"},"bash":{"echo hi*":"AlLoW"}}}`
		if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
		call := toolCall("blocked", "shell", map[string]string{"command": "echo hi > blocked-marker"})
		if viaToolbox {
			a.Workspace.Placement = workspace.ToolPlacement{"shell": true}
			call = model.Call{ID: call.ID, Name: "toolbox", Arguments: `{"run":"shell","arguments":` + call.Arguments + "}"}
		}
		a.Confirm = func(context.Context, ApprovalPrompt) (string, error) {
			t.Error("prompted for a denied command")
			return "no", nil
		}
		a.Provider = scripted(t, []model.Call{call}, nil)
		if err := a.Run(context.Background(), "check policy"); err != nil {
			t.Fatal(err)
		}
		ops := a.Session.Operations()
		if len(ops) != 1 || ops[0].Status != "denied" {
			t.Fatalf("toolbox=%v: %+v", viaToolbox, ops)
		}
		if _, err := os.Stat(filepath.Join(a.Workspace.Root, "blocked-marker")); !os.IsNotExist(err) {
			t.Fatalf("unexpected command effect: %v", err)
		}
	}
}

func TestConfiguredAskHonorsScopedGrantAndFreshChecks(t *testing.T) {
	a, store := newTestAgent(t, "auto")
	a.Profile = store
	path := filepath.Join(store, "settings.json")
	if err := os.WriteFile(path, []byte(`{"permission":{"bash":"ask","web_fetch":"ask"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct{ tool, field, value, same, other string }{
		{"shell", "command", "pwd", "pwd", "pwd -P"},
		{"web_fetch", "url", "https://example.com/a", "https://example.com/b", "https://other.example.com/a"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			prompted := 0
			a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
				prompted++
				if prompted == 1 {
					if p.SessionScope == "" {
						t.Error("missing session scope")
					}
					return "session", nil
				}
				return "no", nil
			}
			for _, step := range []struct {
				value, hook, retry string
				allow              bool
				prompts            int
			}{
				{tc.value, "", "", true, 1}, {tc.same, "", "", true, 1}, {tc.other, "", "", false, 2},
				{tc.same, "ask", "", false, 3}, {tc.same, "", "unknown outcome", false, 4},
			} {
				action, err := a.Workspace.Prepare(ctx, toolCall("call", tc.tool, map[string]string{tc.field: step.value}))
				if err != nil {
					t.Fatal(err)
				}
				allowed, why, err := a.authorize(ctx, "auto", "", step.hook, step.retry, action, new(permissions.Turn), true)
				if err != nil || allowed != step.allow || prompted != step.prompts {
					t.Fatalf("%+v: allowed=%v reason=%s prompts=%d err=%v", step, allowed, why, prompted, err)
				}
			}
		})
	}
}
