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

func TestLegacyTurnFileEvidence(t *testing.T) {
	for _, kind := range []string{"turn_completed", "interrupted"} {
		t.Run(kind, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "legacy-files"
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			raw, err := json.Marshal(legacyFixtureHeader(id, repo))
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), raw, 0600))
			reason := ""
			if kind == "interrupted" {
				reason = `"reason":"failed",`
			}
			journal := fmt.Sprintf(`{"schema_version":3,"seq":1,"timestamp_ms":0,"event":{"user":{"text":"review","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":0,"event":{"%s":{%s"files":[{"path":"old.go","new_path":"new.go","tool_call_id":"r","tool_name":"rename_file","action":4,"status":"01","stale":true},{"path":"readme","tool_call_id":"s","tool_name":"read_file"}]}}}
`, kind, reason)
			requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(journal), 0600))
			d, err := Inspect(root, repo, id, 0)
			requireOK(t, err)
			if len(d.History) != 1 || len(d.History[0].Execution.Files) != 2 {
				t.Fatal(d.History)
			}
			files := d.History[0].Execution.Files
			if f := files[0]; f.Path != "old.go" || f.NewPath == nil || *f.NewPath != "new.go" || f.Action != "rename" || f.Status != "failure" || !f.Stale {
				t.Fatal(f)
			}
			if f := files[1]; f.Action != "unknown" || f.Status != "success" || f.NewPath != nil {
				t.Fatal(f)
			}
			invalid := strings.Replace(journal, `"stale":true`, `"stale":null`, 1)
			requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(invalid), 0600))
			if _, err := Inspect(root, repo, id, 0); err == nil || !strings.Contains(err.Error(), "line 2 is not a valid event") {
				t.Fatalf("invalid file record: %v", err)
			}
		})
	}
}

func TestLegacyFrameEnvelope(t *testing.T) {
	const user = `"event":{"user":{"text":"fix the test"}}`
	for _, tc := range []struct{ fields, wantError string }{
		{`"schema_version":"3","seq":"01","timestamp_ms":"4.0"`, ""},
		{`"schema_version":3e0,"seq":1.0,"timestamp_ms":4`, ""},
		{`"seq":1,"timestamp_ms":4`, ""},
		{`"seq":"18446744073709551615.0","timestamp_ms":4`, "is out of order"},
		{`"seq":18446744073709551616,"timestamp_ms":4`, "is not a valid event"},
		{`"seq":1.25,"timestamp_ms":4`, "is not a valid event"},
		{`"seq":1,"timestamp_ms":4,"extra":0`, "is not a valid event"},
		{`"seq":1,"seq":1,"timestamp_ms":4`, "is not a valid event"},
		{`"Seq":1,"timestamp_ms":4`, "is not a valid event"},
		{`"seq":1,"timestamp_ms":4,"event":{}`, "is not a valid event"},
	} {
		frame, err := decodeLegacyFrame([]byte("{"+tc.fields+","+user+"}"), 1, true)
		if tc.wantError != "" {
			if err == nil || err.Error() != "events.jsonl line 1 "+tc.wantError {
				t.Errorf("%s: %v", tc.fields, err)
			}
		} else if err != nil || frame.stamp != 4 || frame.kind != "user" {
			t.Errorf("%s: %+v, %v", tc.fields, frame, err)
		}
	}
}
