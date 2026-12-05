package session

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/model"
)

// Port of fx's phrase, title weighting and distant-hit excerpt cases.
func TestArchiveSearchRanksToolRecords(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	messages := []model.Message{{Role: "user", Content: "Inspect the workspace."}}
	for i, example := range []struct{ name, args, result string }{
		{"read_file", `{"path":"notes.md"}`, "recovery comes first; the session list is second"},
		{"read_file", `{"path":"plan.md"}`, "we fixed session recovery today"},
		{"shell", `{"command":"bun test session-recovery.test.ts"}`, "ok"},
		{"shell", `{"command":"ls"}`, strings.Repeat("資料", 2000) + "2 GB boundary" + strings.Repeat("資料", 2000)},
	} {
		id := fmt.Sprint(i)
		messages = append(messages, model.Message{Role: "assistant", Calls: []model.Call{{ID: id, Name: example.name, Arguments: example.args}}}, model.Message{Role: "tool", ToolCallID: id, Content: example.result})
	}
	messages = append(messages, model.Message{Role: "assistant", Content: "done"})
	s.state.Messages = messages
	s.state.Checkpoints = []Checkpoint{{End: len(messages), Notes: "saved"}}
	found, err := s.SearchArchive([]string{"sessions recovery"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[1] T3 shell", "[2] T2 read_file", "[3] T1 read_file", "3 tool calls (first T1, last T3)"} {
		if !strings.Contains(found, want) {
			t.Fatalf("missing %q in %s", want, found)
		}
	}
	found, err = s.SearchArchive([]string{"2gb"})
	if err != nil || !utf8.ValidString(found) || len(found) > 4000 || !strings.Contains(found, "2 GB boundary") || !strings.Contains(found, "open T4 for all of it") {
		t.Fatalf("bad excerpt: %v, %s", err, found)
	}
}
