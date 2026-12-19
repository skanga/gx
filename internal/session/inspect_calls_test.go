package session

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestInterruptedCallDiagnosticsStayInJournal(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, update := range []string{"", "private runtime update"} {
		if err := s.BeginTurn(model.Message{Role: "user", Content: "test", RuntimeUpdate: update}, "", false); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordModelCall(model.CallRecord{Purpose: "turn", Outcome: "failed", Failure: "offline"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkInterrupted(""); err != nil {
			t.Fatal(err)
		}
	}
	detail, err := Inspect(root, repo, s.ID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.History) != 2 {
		t.Fatal(detail)
	}
	for i, turn := range detail.History {
		data, err := json.Marshal(turn)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "model_calls") || strings.Contains(string(data), "private runtime update") || strings.Contains(string(data), `"execution":`) != (i == 1) {
			t.Fatalf("turn %d: %s", i, data)
		}
		if turn.Execution == nil || len(turn.Execution.ModelCalls) != 1 || turn.Execution.ModelCalls[0].Failure != "offline" {
			t.Fatalf("turn %d lost diagnostics", i)
		}
	}
}
