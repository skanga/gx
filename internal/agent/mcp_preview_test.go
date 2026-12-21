package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestMCPPreviewPreservesEnvelope(t *testing.T) {
	const name = "mcp_docs_lookup"
	for _, failed := range []bool{false, true} {
		text := "found " + strings.Repeat("α<&\n\"\u2028", 600)
		raw, _ := json.Marshal(map[string]any{"server": "docs", "tool": name, "result": map[string]any{
			"content":           []any{map[string]string{"type": "text", "text": text}},
			"structuredContent": map[string]string{"answer": "complete"}, "isError": failed}})
		stored := string(raw)
		if failed {
			stored += "\nMCP tool reported an error"
		}
		history := []model.Message{{Role: "assistant", Calls: []model.Call{{Name: name, ID: "call"}}}, {Role: "tool", ToolCallID: "call", Content: stored}}
		projectToolOutput(history, 1024)
		got := history[1].Content
		var preview struct {
			Server, Tool string
			Result       struct {
				Content            []struct{ Type, Text string }
				Truncated, IsError bool
				Original           int    `json:"original_bytes"`
				Cap                int    `json:"cap_bytes"`
				Handle             string `json:"tool_result_handle"`
			}
		}
		if err := json.Unmarshal([]byte(got), &preview); err != nil {
			t.Fatal(err)
		}
		r := preview.Result
		if len(got) > 1024 || preview.Server != "docs" || preview.Tool != name || !r.Truncated || r.IsError != failed || r.Original != len(raw) || r.Cap != 1024 || r.Handle != session.ResultHandle(stored) || len(r.Content) != 1 || r.Content[0].Type != "text" || !strings.HasPrefix(r.Content[0].Text, "found ") || !strings.HasPrefix(text, r.Content[0].Text) {
			t.Fatal(got)
		}
	}
}
