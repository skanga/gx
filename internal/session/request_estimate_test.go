package session

import (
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
	if len(h) < 4 || h[len(h)-3].Content != "done" || h[len(h)-3].RequestEstimate != nil || h[len(h)-1].RequestEstimate == nil {
		t.Fatalf("unexpected estimates after checkpoint: %+v", h)
	}
}
