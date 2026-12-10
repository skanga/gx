package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/testutil"
)

func TestFileInspectionRulesInAgentTurn(t *testing.T) {
	a, storage := newTestAgent(t, "auto")
	a.Profile = storage
	cfg := `{"session_titles":false,"permission":{"read":{"*":"deny","notes.txt":"allow","ask.txt":"ask"},"grep":{"draft.txt":"deny"},"glob_files":{".":"ask"}}}`
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"draft.txt", "notes.txt", "ask.txt"} {
		if err := os.WriteFile(filepath.Join(a.Workspace.Root, name), []byte(name+" contents"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	prompts := map[string]int{}
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		prompts[prompt.Call.ID]++
		return "deny", nil
	}
	results := map[string]string{}
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		if history[len(history)-1].Role == "user" {
			return model.Message{Role: "assistant", Calls: []model.Call{
				toolCall("draft", "read_file", map[string]string{"path": "draft.txt"}),
				toolCall("notes", "read_file", map[string]string{"path": "notes.txt"}),
				toolCall("ask", "read_file", map[string]string{"path": "ask.txt"}),
				toolCall("grep", "grep_files", map[string]string{"path": "draft.txt", "pattern": "contents"}),
				toolCall("glob", "glob_files", map[string]string{"pattern": "*.txt"}),
			}}, nil
		}
		for _, m := range history {
			if m.Role == "tool" {
				results[m.ToolCallID] = m.Content
			}
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	if err := a.Run(context.Background(), "Inspect the notes."); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(results["notes"], "notes.txt contents") || len(prompts) != 2 || prompts["ask"] != 1 || prompts["glob"] != 1 {
		t.Fatalf("results %v, prompts %v", results, prompts)
	}
	for _, id := range []string{"draft", "ask", "grep", "glob"} {
		if !strings.Contains(strings.ToLower(results[id]), "denied") {
			t.Errorf("%s result %q", id, results[id])
		}
	}
}

func TestFileMutationRulesInAgentTurn(t *testing.T) {
	a, storage := newTestAgent(t, "ask")
	a.Profile = storage
	cfg := `{"session_titles":false,"permission":{"edit":{"*":"allow","blocked":"deny","existing":"deny","prompt":"ask"},"read":{"private.txt":"deny"}}}`
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	root := a.Workspace.Root
	if err := os.MkdirAll(filepath.Join(root, "existing", "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"existing/notes.txt", "private.txt", "same.txt"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var prompts []string
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		prompts = append(prompts, prompt.Call.ID)
		if prompt.Call.ID == "noop-private" && (!prompt.RevealOnly || !strings.Contains(prompt.Explanation, "Reveal that this file already matches?")) {
			t.Errorf("unchanged-file prompt: %+v", prompt)
		}
		return "deny", nil
	}
	write := func(id, path, content string) model.Call {
		return toolCall(id, "write_file", map[string]string{"path": path, "content": content})
	}
	calls := []model.Call{
		write("missing-parent", "blocked/sub/notes.txt", "after"),
		toolCall("existing-parent", "edit_file", map[string]string{"path": "existing/notes.txt", "old_string": "does not match", "new_string": "after"}),
		write("ancestor", "existing/sub/allowed.txt", "after"),
		write("ask-parent", "prompt/sub/notes.txt", "after"),
		write("noop-private", "private.txt", "before"),
		write("noop-public", "same.txt", "before"),
	}
	results := map[string]string{}
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		if history[len(history)-1].Role == "user" {
			return model.Message{Role: "assistant", Calls: calls}, nil
		}
		for _, m := range history {
			if m.Role == "tool" {
				results[m.ToolCallID] = m.Content
			}
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	if err := a.Run(context.Background(), "Apply the fixture changes."); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prompts, []string{"ask-parent", "noop-private"}) {
		t.Errorf("prompts %v", prompts)
	}
	for _, id := range []string{"missing-parent", "existing-parent", "ask-parent", "noop-private"} {
		if !strings.Contains(strings.ToLower(results[id]), "denied") {
			t.Errorf("%s: %s", id, results[id])
		}
	}
	for _, path := range []string{"blocked", "prompt"} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Errorf("%s exists or inaccessible: %v", path, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "existing/sub/allowed.txt")); err != nil || string(b) != "after" {
		t.Errorf("allowed write: %q, %v", b, err)
	}
}

func TestNestedExternalWriteSessionScope(t *testing.T) {
	a, storage := newTestAgent(t, "ask")
	a.Profile = storage
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"session_titles":false,"permission":{"edit":"ask"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	external, other := testutil.Workspace(t), testutil.Workspace(t)
	write := func(id, path string) model.Call {
		return toolCall(id, "write_file", map[string]string{"path": path, "content": id})
	}
	nested := filepath.Join(external, "new", "sub", "file.txt")
	sibling := filepath.Join(external, "sibling.txt")
	outside := filepath.Join(other, "other.txt")
	a.Provider = scripted(t, []model.Call{
		write("initial", nested), write("sibling", sibling),
		toolCall("read", "read_file", map[string]string{"path": sibling}),
		write("outside", outside),
	}, nil)
	var prompts []string
	a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
		prompts = append(prompts, p.Call.ID)
		if p.Call.ID == "initial" {
			if p.SessionScope != fmt.Sprintf("file changes under %q", external) || !strings.Contains(p.Text, p.SessionScope) {
				t.Errorf("session offer for nested write: %q", p.SessionScope)
			}
			return "session", nil
		}
		return "deny", nil
	}
	if err := a.Run(context.Background(), "Write the fixture files."); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prompts, []string{"initial", "read", "outside"}) {
		t.Errorf("prompted for %v", prompts)
	}
	for path, want := range map[string]string{nested: "initial", sibling: "sibling"} {
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("read %s: %q, %v", path, b, err)
		}
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Errorf("unexpected outside write: %v", err)
	}
}

func TestMutationPromptRejectsWildcardGrantRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("wildcard characters are invalid in Windows directory names")
	}
	for _, wildcard := range []string{"*", "?"} {
		t.Run(wildcard, func(t *testing.T) {
			a, _ := newTestAgent(t, "ask")
			dir := filepath.Join(t.TempDir(), "fixture"+wildcard)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "file.txt")
			a.Provider = scripted(t, []model.Call{toolCall("write", "write_file", map[string]string{"path": path, "content": "test"})}, nil)
			if err := a.Run(context.Background(), "Write the fixture."); err != nil {
				t.Fatal(err)
			}
			msgs := a.Session.Messages()
			if !slices.ContainsFunc(msgs, func(m model.Message) bool {
				return m.ToolCallID == "write" && strings.Contains(m.Content, "file mutation permission scope could not be represented safely")
			}) {
				t.Errorf("missing scope error")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("unexpected file: %v", err)
			}
		})
	}
}

func TestMutationRechecksOpenApproval(t *testing.T) {
	for _, change := range []string{"reveal becomes overwrite", "same bytes new file", "directory symlink retargeted", "policy changed"} {
		t.Run(change, func(t *testing.T) {
			a, storage := newTestAgent(t, "ask")
			a.Profile = storage
			settings := filepath.Join(storage, "settings.json")
			if err := os.WriteFile(settings, []byte(`{"session_titles":false,"permission":{"read":"ask"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "file.txt")
			before := "original"
			if change == "reveal becomes overwrite" {
				before = "requested"
			}
			if err := os.WriteFile(path, []byte(before), 0600); err != nil {
				t.Fatal(err)
			}
			submitted := path
			alternate := filepath.Join(testutil.Workspace(t), "file.txt")
			if change == "directory symlink retargeted" {
				submitted = filepath.Join(a.Workspace.Root, "link", "file.txt")
				if err := os.Symlink(dir, filepath.Dir(submitted)); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			a.Provider = scripted(t, []model.Call{toolCall("write", "write_file", map[string]string{"path": submitted, "content": "requested"})}, nil)
			prompts := 0
			a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
				prompts++
				if prompts == 1 {
					switch change {
					case "reveal becomes overwrite":
						if !p.RevealOnly {
							t.Fatal("expected reveal prompt")
						}
						if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
							t.Fatal(err)
						}
					case "same bytes new file":
						if err := os.Rename(path, path+".original"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte(before), 0600); err != nil {
							t.Fatal(err)
						}
					case "directory symlink retargeted":
						if err := os.Remove(filepath.Dir(submitted)); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(filepath.Dir(alternate), filepath.Dir(submitted)); err != nil {
							t.Fatal(err)
						}
					case "policy changed":
						if err := os.WriteFile(settings, []byte(`{"permission":{"edit":"deny"}}`), 0600); err != nil {
							t.Fatal(err)
						}
					}
					return "yes", nil
				}
				if p.RevealOnly {
					t.Fatal("second prompt must cover the mutation")
				}
				if change == "directory symlink retargeted" && !strings.Contains(p.Label, alternate) {
					t.Errorf("rechecked label: %s", p.Label)
				}
				if change == "same bytes new file" {
					return "yes", nil
				}
				return "deny", nil
			}
			if err := a.Run(context.Background(), "Make the requested change."); err != nil {
				t.Fatal(err)
			}
			wantPrompts, wantContents := 2, before
			switch change {
			case "same bytes new file":
				wantContents = "requested"
			case "reveal becomes overwrite":
				wantContents = "changed"
			case "policy changed":
				wantPrompts = 1
			}
			if prompts != wantPrompts {
				t.Errorf("got %d prompts, want %d", prompts, wantPrompts)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != wantContents {
				t.Errorf("file contents %q, %v", b, err)
			}
			if _, err := os.Stat(alternate); !os.IsNotExist(err) {
				t.Errorf("unexpected retargeted write: %v", err)
			}
		})
	}
}
