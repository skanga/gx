package session

import (
	"bytes"
	"os"
	"reflect"
	"testing"
)

// The reference fixture was encoded by fx's runtime/checkpoint.zig from a
// completed user/assistant turn, with seven input tokens.
func TestRestoreFXEngineCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	msgs := s.Messages()
	if len(msgs) != 2 || msgs[0].Content != "hello" || msgs[1].Content != "world" {
		t.Fatalf("restored messages: %v", msgs)
	}
	encoded, err := s.EngineCheckpoint()
	requireOK(t, err)
	history, _, err := decodeEngineHistory(encoded)
	requireOK(t, err)
	if history.Usage.Input == nil || *history.Usage.Input != 7 {
		t.Fatal("lost recorded usage")
	}
	if s.RestoreEngineCheckpoint(data) == nil {
		t.Fatal("restored over an existing conversation")
	}
}

// fx's encoder wrote this fixture after decoding a gx checkpoint with two
// parallel reads. It includes both a successful result and a failed result.
func TestRestoreFXToolCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-tools.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	msgs := s.Messages()
	if len(msgs) != 5 || len(msgs[1].Calls) != 2 || msgs[1].Content != "checking" || msgs[2].Content != "found" || !msgs[3].ToolFailed || msgs[3].ToolCallID != "b" || msgs[4].Content != "world" {
		t.Fatalf("restored tool batch: %+v", msgs)
	}
	ops := s.Operations()
	if len(ops) != 2 || ops[0].Status != "completed" || ops[1].Status != "error" || ops[1].Call.Arguments != `{"path":"b"}` || ops[1].Result != "missing" {
		t.Fatalf("restored tool records: %+v", ops)
	}
	exported, err := s.EngineCheckpoint()
	requireOK(t, err)
	other := NewEphemeral(t.TempDir())
	requireOK(t, other.RestoreEngineCheckpoint(exported))
	if !reflect.DeepEqual(other.Messages(), msgs) || !reflect.DeepEqual(other.Operations(), ops) {
		t.Fatal("tool history changed after a second restore")
	}
}

func TestRestoreFXReplayCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-replay.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	before := s.Messages()
	if before[1].Gateway == nil || before[1].Gateway.Model != "fixture" || !bytes.Contains(before[1].Gateway.Parts[0], []byte("fixture-signature")) ||
		before[4].Gemini == nil || before[4].Gemini.Thoughts[0].Signature != "fixture-signature" {
		t.Fatal("provider replay missing")
	}
	encoded, err := s.EngineCheckpoint()
	requireOK(t, err)
	other := NewEphemeral(t.TempDir())
	requireOK(t, other.RestoreEngineCheckpoint(encoded))
	if !reflect.DeepEqual(before, other.Messages()) {
		t.Fatal("provider replay changed on second restore")
	}
}

// fx decoded a gx Gateway checkpoint and encoded it again to make this fixture.
func TestRestoreFXHostedCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-hosted.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	msgs := s.Messages()
	if len(msgs) != 3 || !msgs[1].StandaloneResponse || len(msgs[1].Calls) != 0 || msgs[2].Content != "world" {
		t.Fatalf("unexpected restored messages: %+v", msgs)
	}
	parts := msgs[1].Gateway.Parts
	if len(parts) != 2 || !bytes.Contains(parts[0], []byte("fixture-signature")) || !bytes.Contains(parts[1], []byte("stored-provider-evidence")) {
		t.Fatalf("unexpected restored tool exchange: %s", parts)
	}
}
