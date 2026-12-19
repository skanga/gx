package session

import (
	"encoding/json"
	"os"
	"testing"
)

func TestRepairCheckpointArguments(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-unrepaired-arguments.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	// The interrupted provider-owned call retains its non-object input on resume.
	hosted := false
	for _, m := range s.ContextMessages() {
		for _, c := range m.Calls {
			if c.Arguments == "[2]" {
				if !c.ProviderExecuted {
					t.Fatal("missing provider provenance", c)
				}
				hosted = true
			}
		}
	}
	if !hosted {
		t.Fatal("no restored provider call in model context")
	}
	data, err = s.EngineCheckpoint()
	requireOK(t, err)
	h, _, err := decodeEngineHistory(data)
	requireOK(t, err)
	want := []string{"{}", "{}", "{}", "  {\"keep\":true}  ", "[2]", "{}", "[2]", "{}"}
	if len(h.History) != len(want) {
		t.Fatalf("restored %d turns, want %d", len(h.History), len(want))
	}
	for i, turn := range h.History {
		if i >= 5 {
			if turn.Call == nil || turn.Call.Arguments != want[i] {
				t.Fatalf("interrupted call %d = %+v", i, turn.Call)
			}
			continue
		}
		step := turn.Execution.Steps[0]
		if args := step.Calls[0].Arguments; args != want[i] {
			t.Errorf("call %d arguments = %q, want %q", i, args, want[i])
		}
		r := step.Results[0]
		switch i {
		case 1, 2:
			if r.Status != "failure" || *r.Output != malformedSavedToolOutput("read_file") || r.Handle != nil || r.Preview != nil || r.Truncated || r.StoredBytes != len(*r.Output) || r.OutputBytes != len(*r.Output) {
				t.Fatalf("malformed call %d result = %+v", i, r)
			}
		case 0, 3:
			if r.Status != "success" || *r.Output != "shortened output" || r.Handle == nil || r.Preview == nil || !r.Truncated {
				t.Fatalf("original result lost on call %d: %+v", i, r)
			}
		case 4:
			if !r.Native || step.Calls[0].ProviderResult == nil || r.Status != "success" {
				t.Fatalf("lost provider result: %+v", step)
			}
		}
	}
}

func TestRequiredCheckpointArguments(t *testing.T) {
	for _, raw := range []string{`{"id":"a","name":"tool"}`, `{"id":"a","name":"tool","arguments_json":null}`} {
		var call checkpointCall
		if err := json.Unmarshal([]byte(raw), &call); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
