package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyBatchAndInterruptedCall(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "legacy-batch"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	raw, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), raw, 0600))
	call := func(id string) string {
		return fmt.Sprintf(`{"tool_call":{"call_id":%q,"tool_name":"shell","arguments_json":"{}"}}`, id)
	}
	result := func(id string) string {
		return fmt.Sprintf(`{"tool_result":{"call_id":%q,"tool_name":"shell","status":"success","artifact_ref":"saved.txt","stored_bytes":20,"output_bytes":100,"preview":"stored preview","completeness":"partial"}}`, id)
	}
	events := []string{
		`{"user":{"text":"check","images":[]}}`, `{"assistant":{"text":"Checking"}}`,
		call("left"), call("right"), result("right"), result("left"),
		`{"steering":{"text":"one more"}}`, call("pending"),
		`{"interrupted":{"reason":"cancelled","partial_text":"stopping"}}`,
		`{"context_checkpoint":{"covers_through_seq":9,"summary":"one interrupted turn"}}`,
	}
	writeEvents := func(records []string) {
		t.Helper()
		var b strings.Builder
		for i, e := range records {
			fmt.Fprintf(&b, "{\"schema_version\":3,\"seq\":%d,\"timestamp_ms\":0,\"event\":%s}\n", i+1, e)
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(b.String()), 0600))
	}
	writeEvents(events)
	d, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	if len(d.History) != 2 || d.History[1].CompactedSummary == nil || d.History[1].Removed != 1 || d.History[1].Compactions != 1 {
		t.Fatal(d)
	}
	turn := d.History[0]
	if turn.Call == nil || turn.Call.ID != "pending" || turn.Assistant == nil || *turn.Assistant != "stopping" || len(turn.Execution.Steps) != 1 || turn.TerminalReason != "cancelled" {
		t.Fatal(turn)
	}
	step := turn.Execution.Steps[0]
	if step.Assistant == nil || *step.Assistant != "Checking" || len(step.Results) != 2 || step.Results[0].ID != "right" || step.Results[1].ID != "left" {
		t.Fatal(step)
	}
	if r := step.Results[0]; r.ResultMetadata == nil || !r.Truncated || r.StoredBytes != 20 || r.OutputBytes != 100 || r.Output != "stored preview" || r.Handle != "saved.txt" {
		t.Fatal(r)
	}
	if len(turn.Execution.Steering) != 1 || turn.Execution.Steering[0].After != 1 {
		t.Fatal(turn.Execution.Steering)
	}
	events[4] = result("missing")
	writeEvents(events)
	if _, err := Inspect(root, repo, id, 0); err == nil || !strings.Contains(err.Error(), "line 5 does not fit its turn") {
		t.Fatal(err)
	}
}

func TestLegacyInterruptionReasonTags(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{`0`, "cancelled"}, {`"01"`, "failed"}, {`"failed"`, "failed"}, {`"not-a-reason"`, ""}, {`1.0`, ""}, {`"-0"`, ""}, {`null`, ""},
	} {
		payload := fmt.Sprintf(`{"seq":1,"timestamp_ms":1,"event":{"interrupted":{"reason":%s}}}`, tc.reason)
		frame, err := decodeLegacyFrame([]byte(payload), 1, true)
		if tc.want == "" {
			if err == nil || err.Error() != "events.jsonl line 1 is not a valid event" {
				t.Errorf("tag %s: %v", tc.reason, err)
			}
			continue
		}
		requireOK(t, err)
		var event struct{ Reason string }
		requireOK(t, json.Unmarshal(frame.data, &event))
		if event.Reason != tc.want {
			t.Errorf("tag %s: got %q, want %q", tc.reason, event.Reason, tc.want)
		}
	}
}
