package session

import (
	"reflect"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestResumedCheckpointIgnoresEarlierRequestMeasurements(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	appendTurn := func(prompt string) {
		t.Helper()
		if err := s.Append(model.Message{Role: "user", Content: prompt}); err != nil {
			t.Fatal(err)
		}
		if err := s.AppendReply(model.Message{Role: "assistant", Content: "done", RequestEstimate: &model.RequestEstimate{Model: "fixture", Bytes: 100}}); err != nil {
			t.Fatal(err)
		}
	}
	appendTurn("first")
	appendTurn("second")
	if err := s.SaveCheckpoint(0, 2, "first done", CompactionFollowUp{}, ""); err != nil {
		t.Fatal(err)
	}
	appendTurn("third")
	s.Close()
	s, err = OpenID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := s.ContextMessages()
	_, _, prefix := s.ProviderCompactionWindow(1)
	if len(prefix) != 3 || !reflect.DeepEqual(h[:len(prefix)], prefix) {
		t.Fatalf("provider compaction and conversation disagree on their shared prefix: %+v", prefix)
	}
	if len(h) < 4 || h[len(h)-3].Content != "done" || h[len(h)-3].RequestEstimate != nil || h[len(h)-1].RequestEstimate == nil {
		t.Fatalf("unexpected estimates after checkpoint: %+v", h)
	}
}

func TestBoundReasoningCutKeepsOpenPromptAndSteering(t *testing.T) {
	s, err := Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	call := model.Call{ID: "one", Name: "read_file", Arguments: `{"path":"README.md"}`}
	msgs := []model.Message{
		{Role: "user", Content: "inspect"},
		{Role: "assistant", Calls: []model.Call{call}, Codex: &model.CodexReplay{Model: "gpt-6", Items: []model.ReasoningItem{{Encrypted: "old"}}}},
		{Role: "tool", ToolCallID: "one", Content: "read complete"},
		{Role: "steering", Content: "also explain the file"},
	}
	for _, m := range msgs {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	start, end, _ := s.CompactionWindow(4, true)
	if start != 0 || end != 3 {
		t.Fatalf("cut [%d,%d)", start, end)
	}
	if err := s.SaveCheckpoint(start, end, "saved tool result", CompactionFollowUp{}, ""); err != nil {
		t.Fatal(err)
	}
	h := s.ContextMessages()
	if len(h) != 3 || h[1].Content != "inspect" || !h[0].CompactionHandoff || !strings.Contains(h[2].Content, "also explain the file") || s.NeedsReasoningRefold() {
		t.Fatal(h)
	}
}

func TestLegacyReplayWithCurrentUsageRecord(t *testing.T) {
	m := model.Message{Role: "assistant", Codex: &model.CodexReplay{Model: "gpt-6", Items: []model.ReasoningItem{{Encrypted: "old format"}}}, RequestEstimate: &model.RequestEstimate{Checkpoints: 1}}
	s := Session{state: snapshot{Messages: []model.Message{{Role: "user"}, m}, Checkpoints: []Checkpoint{{End: 1}}}}
	if s.NeedsReasoningRefold() {
		t.Fatal("current usage identifies a replay produced after the checkpoint")
	}
	s.state.Messages[1].RequestEstimate = nil
	if !s.NeedsReasoningRefold() {
		t.Fatal("legacy replay of unknown age needs a new summary")
	}
	s.state.Messages[1].Codex = &model.CodexReplay{Model: "gpt-6", Parts: `[{"type":"reasoning","encrypted_content":"imported"}]`}
	if !s.NeedsReasoningRefold() {
		t.Fatal("imported Responses replay kept against a replaced prefix")
	}
}

func TestAnthropicReplaySurvivesResume(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	if err := s.Append(model.Message{Role: "user", Content: "inspect"}); err != nil {
		t.Fatal(err)
	}
	replay := &model.AnthropicReplay{Connection: "authority", Model: "claude-opus-4-6", Blocks: []model.ThinkingBlock{{Text: "thought", Signature: "signed"}}}
	if err := s.AppendReply(model.Message{Role: "assistant", Content: "done", Anthropic: replay}); err != nil {
		t.Fatal(err)
	}
	replay.Blocks[0].Signature = "changed by caller"
	s.Close()
	s, err = OpenID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := s.ContextMessages()
	got := h[len(h)-1]
	if got.Anthropic == nil || len(got.Anthropic.Blocks) != 1 || got.Anthropic.Blocks[0].Signature != "signed" || !boundReplay(got) {
		t.Fatal(got)
	}
}
