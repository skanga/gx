package session

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestCheckpointShellOutput(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-shell-output.fxcp")
	requireOK(t, err)
	for i := 0; i < 2; i++ {
		root, repo := t.TempDir(), t.TempDir()
		s := newSession(t, root, repo)
		requireOK(t, s.RestoreEngineCheckpoint(data))
		detail, err := Inspect(root, repo, s.ID(), 0)
		requireOK(t, err)
		result := detail.History[0].Execution.Steps[0].Results[0]
		if result.Output != "FAIL example.TestAdd" || result.Status != "failure" || result.ResultMetadata == nil || !result.Truncated || result.Preview == nil || *result.Preview != result.Output || result.StoredBytes != 831 || result.OutputBytes != 831 {
			t.Fatal(result)
		}
		ops := s.Operations()
		if len(ops) != 1 || ops[0].CommandProcessLabel() != "exit code 1" || ops[0].CheckpointCommand.Replay.Kind != "available" || *ops[0].CheckpointCommand.Replay.Handle != "fx-command-replay-fixture.bin" || *ops[0].CheckpointCommand.Replay.Bytes != 855 {
			t.Fatal(ops)
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
	}
}

func TestSuccessfulCheckpointCommandWithStreamByteCounts(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-shell-output.fxcp")
	requireOK(t, err)
	h, _, err := decodeEngineHistory(data)
	requireOK(t, err)
	step := h.History[0].Execution.Steps[0]
	result := &step.Results[0]
	result.CommandReplay = nil
	result.CommandPresentation = nil
	result.Status = "success"
	msgs, ops, err := step.messages(map[string]model.Call{}, nil)
	requireOK(t, err)
	if len(msgs) != 2 || len(ops) != 1 || ops[0].CheckpointCommand == nil || ops[0].CheckpointCommand.OutputBytes != 831 || ops[0].CommandProcessLabel() != "" {
		t.Fatal(msgs, ops)
	}
}

func TestNativeCommandCheckpointStatus(t *testing.T) {
	exit, signal := 1, 9
	for _, tc := range []struct {
		meta model.CommandResult
		want string
	}{
		{model.CommandResult{ExitCode: &exit}, "exit code 1"},
		{model.CommandResult{Signal: &signal}, "signal 9"},
		{model.CommandResult{Signal: &signal, TimedOut: true}, "timed out"},
		{model.CommandResult{OutputIncomplete: true}, "output capture failed"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			s := NewEphemeral(t.TempDir())
			call := model.Call{ID: "c", Name: "shell", Arguments: `{"action":"run","command":"go test ./..."}`}
			requireOK(t, s.Append(model.Message{Role: "user", Content: "run tests"}))
			requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
			requireOK(t, s.Start(call, "allowed"))
			requireOK(t, s.FinishTool(call.ID, "error", ToolResultRecord{Text: "failed", CommandResult: &tc.meta}))
			requireOK(t, s.Append(model.Message{Role: "assistant", Content: "failed"}))
			data, err := s.EngineCheckpoint()
			requireOK(t, err)
			other := NewEphemeral(t.TempDir())
			requireOK(t, other.RestoreEngineCheckpoint(data))
			if got := other.Operations()[0].CommandProcessLabel(); got != tc.want {
				t.Fatalf("process status = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckpointRejectsMalformedShellMetadata(t *testing.T) {
	for _, raw := range []string{`{"kind":"timed_out"}`, `{"kind":"timed_out","value":1}`, `{"kind":"exit_code","value":null}`, `{"kind":"signal","value":-1}`, `{"kind":"signal","value":4294967296}`} {
		var process checkpointProcess
		if json.Unmarshal([]byte(raw), &process) == nil {
			t.Errorf("accepted process %s", raw)
		}
	}
	for _, raw := range []string{`{"kind":"unavailable","handle":null}`, `{"kind":"available","handle":"h"}`, `{"kind":"available","handle":"h","framed_bytes":-1}`} {
		var replay checkpointOutputReplay
		if json.Unmarshal([]byte(raw), &replay) == nil {
			t.Errorf("accepted replay %s", raw)
		}
	}
}

func TestCheckpointTerminalActions(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-terminal-actions.fxcp")
	requireOK(t, err)
	want := []string{"Exited 3", "Terminated by signal 15", "Started", "Condition met", "Wait limit reached", "Cancelled", "Failed · terminal session was lost"}
	for round := 0; round < 2; round++ {
		s := NewEphemeral(t.TempDir())
		requireOK(t, s.RestoreEngineCheckpoint(data))
		ops := s.Operations()
		if len(ops) != len(want) {
			t.Fatalf("restored %d operations, want %d", len(ops), len(want))
		}
		for i, op := range ops {
			if got := op.TerminalActionLabel(); got != want[i] {
				t.Errorf("operation %d label = %q, want %q", i, got, want[i])
			}
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
	}
}

func TestCheckpointRejectsMalformedTerminalActions(t *testing.T) {
	for _, raw := range []string{
		`{"kind":"failed","code":"unknown"}`,
		`{"kind":"returned","outcome":null}`,
		`{"kind":"returned","outcome":{"kind":"started"}}`,
		`{"kind":"returned","outcome":{"kind":"cancelled","value":1}}`,
		`{"kind":"returned","outcome":{"kind":"exited","value":2147483648}}`,
		`{"kind":"returned","outcome":{"kind":"signal","value":-1}}`,
	} {
		var action checkpointTerminalAction
		if json.Unmarshal([]byte(raw), &action) == nil {
			t.Errorf("accepted terminal action %s", raw)
		}
	}
}

func TestHandledFileReadCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-handled-output.fxcp")
	requireOK(t, err)
	for round := 0; round < 2; round++ {
		root, repo := t.TempDir(), t.TempDir()
		s := newSession(t, root, repo)
		requireOK(t, s.RestoreEngineCheckpoint(data))
		detail, err := Inspect(root, repo, s.ID(), 0)
		requireOK(t, err)
		r := detail.History[0].Execution.Steps[0].Results[0]
		wantHandle := ResultHandle(strings.Repeat("x", 800))
		if r.ResultMetadata == nil || r.Handle != wantHandle || r.Output != "shortened output" || r.Preview == nil || *r.Preview != "x..." || r.StoredBytes != 800 || r.OutputBytes != 900 || !r.Truncated {
			t.Fatalf("unexpected restored output: %+v", r)
		}
		if _, err := s.ToolResult(r.Handle); err == nil {
			t.Fatal("preview was served as the external result body")
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
	}
}
