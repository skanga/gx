package session

import (
	"os"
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
