package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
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
