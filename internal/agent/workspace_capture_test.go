package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func TestWorkspaceCaptureTurn(t *testing.T) {
	a, profile := newTestAgent(t, "full-access")
	a.Profile = profile
	root := a.Workspace.Root
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	git(root, "init", "-q")
	settings := []byte(`{"experimental":{"workspace_capture":true}}`)
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, ".gx.json"), settings)
	a.Provider = scripted(t, nil, nil)
	if err := a.Run(context.Background(), "before opt-in"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(profile, "captures")); !os.IsNotExist(err) {
		t.Fatal("project opted into capture", err)
	}
	local, err := json.Marshal(map[string]any{"experimental": map[string]bool{"workspace_capture": false}, "workspaces": map[string]any{root: map[string]json.RawMessage{"experimental": json.RawMessage(`{"workspace_capture":true}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(profile, "settings.json"), local)
	write(filepath.Join(root, "a.txt"), []byte("before"))
	write(filepath.Join(root, ".env"), []byte("secret"))
	a.Provider = scripted(t, []model.Call{toolCall("edit", "edit_file", map[string]string{"path": "a.txt", "old_string": "before", "new_string": "after"})}, nil)
	if err := a.Run(context.Background(), "edit a.txt"); err != nil {
		t.Fatal(err)
	}
	d, err := session.Inspect(profile, root, a.Session.ID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.History) != 2 || d.History[1].Execution == nil {
		t.Fatalf("%+v", d.History)
	}
	records := d.History[1].Execution.WorkspaceCaptures
	stores, err := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 || len(records) != 2 {
		t.Fatalf("stores=%v records=%s err=%v", stores, records, err)
	}
	for i, raw := range records {
		var r struct{ Phase, Reason, Status, Tree string }
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if r.Phase != []string{"start", "end"}[i] || r.Reason != "sensitive" || r.Status != "partial" {
			t.Fatalf("%s", raw)
		}
		if content := strings.TrimSpace(git(stores[0], "show", r.Tree+":a.txt")); content != []string{"before", "after"}[i] {
			t.Fatal(content)
		}
	}
	for _, m := range a.Session.ContextMessages() {
		if len(m.WorkspaceCaptures) != 0 {
			t.Fatal("capture leaked into provider history")
		}
	}
	// Reaching another worktree captures it before the call mutates it.
	other := t.TempDir()
	git(other, "init", "-q")
	a.Workspace.AdditionalDirectories = []string{other}
	target := filepath.Join(other, "created.txt")
	a.Provider = scripted(t, []model.Call{toolCall("outside", "write_file", map[string]string{"path": target, "content": "made"})}, nil)
	if err := a.Run(context.Background(), "write in the other repository"); err != nil {
		t.Fatal(err)
	}
	d, err = session.Inspect(profile, root, a.Session.ID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	records = d.History[2].Execution.WorkspaceCaptures
	if len(records) != 4 {
		t.Fatalf("other repository: %s", records)
	}
	for i, raw := range records {
		var r struct {
			Root        string `json:"work_tree"`
			Phase, Tree string
			Trigger     string `json:"trigger_tool"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		// Git may expand the temporary directory's Windows 8.3 name.
		wantDir, err := os.Stat([]string{root, other, root, other}[i])
		if err != nil {
			t.Fatal(err)
		}
		gotDir, err := os.Stat(r.Root)
		if err != nil {
			t.Fatalf("capture %s: %v", raw, err)
		}
		if !os.SameFile(wantDir, gotDir) || r.Phase != []string{"start", "start", "end", "end"}[i] || r.Trigger != []string{"", "write_file", "", ""}[i] {
			t.Fatalf("%s", raw)
		}
		if i == 1 || i == 3 {
			all, _ := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
			for _, store := range all {
				if store == stores[0] {
					continue
				}
				names := git(store, "ls-tree", "--name-only", r.Tree)
				if strings.Contains(names, "created.txt") != (r.Phase == "end") {
					t.Fatalf("phase %s tree %s", r.Phase, names)
				}
			}
		}
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		cancel(ErrUserInterrupt)
		return model.Message{}, context.Canceled
	})
	if err := a.Run(ctx, "interrupted prompt"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	a.Session, err = session.OpenID(profile, root, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Provider = scripted(t, nil, nil)
	if err := a.Run(context.Background(), "resumed prompt"); err != nil {
		t.Fatal(err)
	}
	d, err = session.Inspect(profile, root, id, 0)
	if err != nil || len(d.History) != 5 {
		t.Fatal(d, err)
	}
	for _, i := range []int{3, 4} {
		if got := d.History[i]; got.Execution == nil || len(got.Execution.WorkspaceCaptures) != 2 {
			t.Fatalf("turn %d: %+v", i, got)
		}
	}
	if !strings.Contains(string(d.History[3].Execution.WorkspaceCaptures[1]), `"reason":"cancelled"`) {
		t.Fatal(d.History[3])
	}

}

func TestOverBudgetTurnKeepsAnswer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX sparse file")
	}
	a, profile := newTestAgent(t, "full-access")
	a.Profile = profile
	root := a.Workspace.Root
	cmd := exec.Command("git", "init", "-q", root)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"experimental":{"workspace_capture":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.Provider = scripted(t, nil, nil)
	if err := a.Run(context.Background(), "with room"); err != nil {
		t.Fatal(err)
	}
	src := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.Open(profile, root, false)
	if err != nil {
		t.Fatal(err)
	}
	ballast, err := os.Create(filepath.Join(profile, "captures", "ballast"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(ballast.Truncate(6<<30), ballast.Close()); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "over budget"); err != nil {
		t.Fatal(err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := session.Inspect(profile, root, id, 0)
	if err != nil || len(d.History) != 1 || d.History[0].Assistant == nil || *d.History[0].Assistant != "done" {
		t.Fatal(d, err)
	}
	got := d.History[0].Execution.WorkspaceCaptures
	if len(got) != 2 {
		t.Fatalf("%s", got)
	}
	for _, raw := range got {
		var r struct{ Reason, Status string }
		if err := json.Unmarshal(raw, &r); err != nil || r.Reason != "budget" || r.Status != "unavailable" {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(profile, "captures", "evictions.jsonl"))
	if err != nil || !strings.Contains(string(data), `"reason":"budget"`) || !strings.Contains(string(data), `"phase":"done"`) {
		t.Fatalf("%s %v", data, err)
	}
	if _, err := session.Inspect(profile, root, src, 0); err != nil {
		t.Fatal("source transcript lost", err)
	}
}

func TestDelegatedWorktreeCapturesSurviveFork(t *testing.T) {
	a, storage := newTestAgent(t, "full-access")
	a.Profile, a.HookSurface = storage, "ask"
	repo := a.Workspace.Root
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"experimental":{"workspace_capture":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return scripted(t, nil, nil), "fixture"
	}
	a.Provider = scripted(t, []model.Call{toolCall("delegate", "subagent", map[string]string{"action": "message", "agent": "reviewer", "message": "Review the workspace."})}, nil)
	if err := a.Run(context.Background(), "Delegate a review."); err != nil {
		t.Fatal(err)
	}
	parentID := a.Session.ID()
	child, err := session.Inspect(storage, repo, parentID+"/reviewer", 0)
	if err != nil || len(child.History) != 1 || child.History[0].Execution == nil {
		t.Fatal(child, err)
	}
	records := child.History[0].Execution.WorkspaceCaptures
	if len(records) != 2 {
		t.Fatalf("%s", records)
	}
	var ref string
	for i, raw := range records {
		var r struct{ Status, Ref, Phase string }
		if err := json.Unmarshal(raw, &r); err != nil || r.Status != "complete" || r.Phase != []string{"start", "end"}[i] {
			t.Fatalf("%s %v", raw, err)
		}
		if ref != "" && r.Ref != ref {
			t.Fatalf("child switched capture refs: %s", raw)
		}
		ref = r.Ref
	}
	fork, err := session.ForkID(storage, repo, parentID)
	if err != nil || fork.CopiedAgents != 1 {
		t.Fatal(fork, err)
	}
	stores, err := filepath.Glob(filepath.Join(storage, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 {
		t.Fatal(stores, err)
	}
	cmd := exec.Command("git", "--git-dir", stores[0], "for-each-ref", "--format=%(objectname)", "refs/gx/sessions/")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tips := map[string]int{}
	for _, oid := range strings.Fields(string(out)) {
		tips[oid]++
	}
	if len(tips) != 2 {
		t.Fatalf("parent and child capture tips: %s", out)
	}
	for _, count := range tips {
		if count != 2 {
			t.Fatalf("fork did not pin both refs: %s", out)
		}
	}
}
