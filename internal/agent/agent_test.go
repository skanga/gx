package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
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
	a := &Agent{Workspace: w, Session: s, Mode: mode, Print: func(string) {}, Confirm: func(context.Context, string) (bool, error) { t.Fatal("unexpected user prompt"); return false, nil }}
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
	a.Confirm = func(_ context.Context, question string) (bool, error) {
		prompted = true
		for _, want := range []string{"edit_file", "-before", "+after"} {
			if !strings.Contains(question, want) {
				t.Errorf("preview missing %q: %s", want, question)
			}
		}
		return true, os.WriteFile(target, []byte("user edit\n"), 0644)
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
	prompts := 0
	a.Confirm = func(_ context.Context, s string) (bool, error) {
		prompts++
		if !strings.Contains(s, "review service offline") || !strings.Contains(s, outside) {
			t.Fatal(s)
		}
		return false, nil
	}
	if err := a.Run(context.Background(), "update external file"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "before" || prompts != 1 || reviews != 1 || a.Session.Operations()[0].Status != "denied" {
		t.Fatal(string(data), err, prompts, reviews)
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
			if result.Role != "tool" || !strings.Contains(result.Content, "app-specific note") || strings.Contains(result.Content, "library-only instruction") {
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
	a.Provider = scripted(t, []model.Call{other, retry}, nil)
	prompts := 0
	a.Confirm = func(_ context.Context, s string) (bool, error) {
		prompts++
		if !strings.Contains(s, "pwd") {
			t.Fatal(s)
		}
		return false, nil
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
		result := h[len(h)-2]
		if result.ToolCallID != "read" || !strings.Contains(result.Content, "nested policy") {
			t.Fatal(result)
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
