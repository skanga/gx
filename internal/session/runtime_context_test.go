package session

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestRuntimeContextUpdatesAtToolBoundary(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	if err := s.BeginTurn(model.Message{Role: "user", Content: "work"}, "", false); err != nil {
		t.Fatal(err)
	}
	prepare := func(current, frozen string) {
		t.Helper()
		got, err := s.PrepareRuntimeContext(current)
		if err != nil || got != frozen {
			t.Fatalf("context %q: header %q, error %v", current, got, err)
		}
	}
	prepare("branch A", "branch A")
	call := model.Call{ID: "branch", Name: "shell", Arguments: "{}"}
	for _, m := range []model.Message{{Role: "assistant", Calls: []model.Call{call}}, {Role: "tool", ToolCallID: call.ID, Content: "switched"}} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	prepare("branch B", "branch A")
	prepare("branch B", "branch A")
	h := s.ContextMessages()
	if len(h) != 4 || h[2].ToolCallID != call.ID || !h[3].RuntimeNote || !strings.Contains(h[3].Content, "branch B") {
		t.Fatal(h)
	}
	block := model.Message{Gateway: &model.GatewayReplay{Model: "openai/gpt-6", Parts: []json.RawMessage{json.RawMessage(`{"type":"custom","kind":"openai.compaction","providerOptions":{"openai":{"itemId":"saved"}}}`)}}}
	if err := s.SaveGatewayCheckpoint(0, 3, block); err != nil {
		t.Fatal(err)
	}
	prepare("branch B", "branch A")
	h = s.ContextMessages()
	if len(h) != 3 || !h[0].CompactionHandoff || h[1].Content != "work" || !h[2].RuntimeNote || !strings.Contains(h[2].Content, "branch B") {
		t.Fatal(h)
	}
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "done"}))
	b, err := s.EngineCheckpoint()
	requireOK(t, err)
	dst := NewEphemeral(t.TempDir())
	requireOK(t, dst.RestoreEngineCheckpoint(b))
	h = dst.ContextMessages()
	base, latest := runtimeHistory(dst.state)
	if len(h) != 4 || h[0].Gateway == nil || h[1].Content != "work" || !h[2].RuntimeNote || h[2].Content != runtimeUpdateMessage("branch B").Content || h[3].Content != "done" || base != "branch A" || latest != "branch B" {
		t.Fatalf("restored compacted context: %q, %q, %+v", base, latest, h)
	}

}

func TestLegacyPrefixGetsRuntimeUpdateAtNextPrompt(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	for _, m := range []model.Message{{Role: "user", Content: "old"}, {Role: "assistant", Content: "signed reply"}} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.BeginTurn(model.Message{Role: "user", Content: "continue"}, "", false); err != nil {
		t.Fatal(err)
	}
	got, err := s.PrepareRuntimeContext("new context")
	if err != nil || got != "" {
		t.Fatalf("legacy header changed: %q %v", got, err)
	}
	h := s.ContextMessages()
	if len(h) != 4 || h[1].Content != "signed reply" || h[2].Content != "continue" || !h[3].RuntimeNote {
		t.Fatal(h)
	}
}

func TestForkRetainsFrozenRuntimeAndLastUpdate(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, current := range []string{"first model", "second model"} {
		if err := s.BeginTurn(model.Message{Role: "user", Content: "continue"}, "", false); err != nil {
			t.Fatal(err)
		}
		if base, err := s.PrepareRuntimeContext(current); err != nil || base != "first model" {
			t.Fatal(base, err)
		}
		if err := s.AppendReply(model.Message{Role: "assistant", Content: "done"}); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ForkID(root, repo, s.ID())
	if err != nil {
		t.Fatal(err)
	}
	fork, err := OpenID(root, repo, result.ForkID)
	if err != nil {
		t.Fatal(err)
	}
	defer fork.Close()
	if err := fork.BeginTurn(model.Message{Role: "user", Content: "next"}, "", false); err != nil {
		t.Fatal(err)
	}
	if base, err := fork.PrepareRuntimeContext("second model"); err != nil || base != "first model" {
		t.Fatal(base, err)
	}
	h := fork.ContextMessages()
	if len(h) != 6 || h[2].Content != "continue" || !h[3].RuntimeNote || h[5].Content != "next" {
		t.Fatal(h)
	}
}
