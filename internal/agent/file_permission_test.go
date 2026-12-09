package agent

import (
	"context"
	"os"
	"path/filepath"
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
