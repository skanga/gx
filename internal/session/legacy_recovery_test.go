package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestConvertLegacyRecoveryEnvelope(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id = "RecoveryRoot"
	dir := filepath.Join(home, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	log := `{"schema_version":3,"seq":1,"timestamp_ms":10,"event":{"user":{"text":"keep this turn","images":[]}}}` + "\n"
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(log), 0600))
	path := filepath.Join(dir, "recovery.json")
	for _, body := range []string{
		`{"Conversation_Seq":0,"checkpoint":null}`,
		`{"conversation_seq":0,"Checkpoint":null}`,
		`{"conversation_seq":1,"checkpoint":null}`,
	} {
		requireOK(t, os.WriteFile(path, []byte(body), 0600))
		report, err := ConvertLegacySessions(home)
		requireOK(t, err)
		if report.Converted != 0 || len(report.Skipped) != 1 || report.Skipped[0].Reason != "recovery.json can't be read (InvalidRecoveryCheckpoint)" {
			t.Fatal(report)
		}
		saved, err := os.ReadFile(path)
		requireOK(t, err)
		if string(saved) != body {
			t.Fatalf("failed conversion changed the checkpoint to %q", saved)
		}
	}
	// An older checkpoint can be dropped even when its body is unusable.
	requireOK(t, os.WriteFile(path, []byte(`{"conversation_seq":"0.0","checkpoint":null}`), 0600))
	report, err := ConvertLegacySessions(home)
	requireOK(t, err)
	if report.Converted != 1 || len(report.Skipped) != 0 {
		t.Fatal(report)
	}
}

func TestImportLegacyRecoveryCheckpoint(t *testing.T) {
	const id = "RecoveryRoot"
	for _, tc := range []struct {
		name             string
		seq              int
		key, value       string
		invalid, partial bool
	}{
		{"matching", 5, "", "", false, true}, {"old", 4, "", "", false, false}, {"future", 6, "", "", true, false},
		{"malformed", 5, "tool_state", "undeclared", true, false}, {"unknown field", 5, "extra", "unexpected", true, false},
		{"stale body ignored", 4, "action", "unknown", false, false},
		{"closed valid", 6, "", "", false, false},
		{"spent retry budget", 5, "", "", false, true},
		{"empty retired model", 5, "", "", false, true},
		{"malformed saved arguments", 5, "", "", false, true},
		{"saved file review", 5, "", "", false, true},
		{"competing review sources", 5, "", "", true, false},
		{"invalid command presentation", 5, "", "", true, false},
		{"base64 UTF-8 partial", 5, "", "", true, false},
		{"closed binary partial", 6, "", "", false, false},
		{"closed malformed step", 6, "", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(home, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			save := func(file string, v any) {
				t.Helper()
				raw, err := json.Marshal(v)
				requireOK(t, err)
				requireOK(t, os.WriteFile(filepath.Join(dir, file), raw, 0600))
			}
			h := legacyFixtureHeader(id, repo)
			h.Updated = 10
			save("session.json", h)
			var log bytes.Buffer
			events := []string{
				`{"user":{"text":"previous","images":[]}}`, `{"assistant":{"text":"first answer"}}`, `{"turn_completed":{"files":[]}}`,
				`{"user":{"text":"journal prompt","images":[],"work_id":"original-work"}}`,
				`{"tool_call":{"call_id":"same","tool_name":"shell","arguments_json":"{}"}}`,
			}
			closed := strings.HasPrefix(tc.name, "closed ")
			if closed {
				events[4] = `{"assistant":{"text":"committed"}}`
				events = append(events, `{"turn_completed":{"files":[]}}`)
			}
			for i, event := range events {
				fmt.Fprintf(&log, "{\"schema_version\":3,\"seq\":%d,\"timestamp_ms\":10,\"event\":%s}\n", i+1, event)
			}
			requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), log.Bytes(), 0600))
			savedBody := "saved body" + strings.Repeat("x", 4085) + "界tail"
			result := map[string]any{"tool_call_id": "same", "tool_name": "read_file", "status": "success", "output": savedBody, "output_handle": nil, "preview": nil, "output_bytes": len(savedBody), "stored_output_bytes": len(savedBody), "truncated": false, "provider_native": false, "created_at_ms": 10, "permission_feedback": []any{}, "committed_file_presentation": nil, "command_output_replay": nil, "command_process_presentation": nil, "terminal_action_presentation": nil, "review_feedback": false}
			call := map[string]any{"id": "same", "name": "read_file", "arguments_json": "{}", "provider_result": nil}
			step := map[string]any{"assistant": "looking", "tool_calls": []any{call}, "tool_results": []any{result}, "provider_replay": nil}
			checkpoint := map[string]any{"version": 2, "turn_id": 1, "user": map[string]any{"text": "recovered prompt", "images": []any{}}, "assistant_source": "recovered partial", "execution": map[string]any{"schema_version": 10, "tool_steps": []any{step}, "files": []any{}, "steering": []any{map[string]any{"text": "note", "assistant_prefix": nil, "after_tool_step_count": 1}}, "turn_summary": nil}, "cause": "response_interrupted", "action": "continuing_response", "tool_state": "confirmed", "authority": map[string]any{"provider": "gateway", "model": "old-model", "credential_source": nil, "credential_identity": nil}, "requested_fast_mode": false, "fast_mode": false, "max_provider_attempts": 4, "consumed_provider_attempts": 2, "outstanding_reservation": false}
			if tc.name == "closed malformed step" {
				step["assistant"] = 42
			}
			switch tc.name {
			case "saved file review", "competing review sources":
				call["name"], result["tool_name"] = "edit_file", "edit_file"
				pack := []byte(`{"previous_content":"old\n","after_content":"new\n"}`)
				source, digest := sha256.Sum256([]byte("same")), sha256.Sum256(pack)
				handle := fmt.Sprintf("diff-%x-%x.json", source[:8], digest[:8])
				store := filepath.Join(dir, "tool-results")
				requireOK(t, os.MkdirAll(store, 0700))
				requireOK(t, os.WriteFile(filepath.Join(store, handle), pack, 0600))
				presentation := map[string]any{"path": "add.go", "kind": "edited", "lines": []any{}, "additions": 1, "deletions": 1, "truncated": true, "previous_content": nil, "after_content": nil, "lifecycle_id": nil, "content_handle": handle}
				if tc.name == "competing review sources" {
					presentation["previous_content"] = "different version"
				}
				result["committed_file_presentation"] = presentation
			case "spent retry budget":
				checkpoint["consumed_provider_attempts"] = 4
				checkpoint["outstanding_reservation"] = true
			case "malformed saved arguments":
				call["arguments_json"] = `{"path":`
			case "invalid command presentation":
				result["command_process_presentation"] = map[string]string{"kind": "unexpected"}
			case "empty retired model":
				checkpoint["authority"].(map[string]any)["model"] = ""
			case "base64 UTF-8 partial":
				checkpoint["assistant_source"] = json.RawMessage(`{"encoding":"base64","data":"YWJj"}`)
			case "closed binary partial":
				checkpoint["assistant_source"] = json.RawMessage(`{"encoding":"base64","data":"/w=="}`)
			}
			if tc.key != "" {
				checkpoint[tc.key] = tc.value
			}
			save("recovery.json", map[string]any{"conversation_seq": tc.seq, "checkpoint": checkpoint})
			before, err := os.ReadFile(filepath.Join(dir, "recovery.json"))
			requireOK(t, err)
			s, err := OpenStoredID(home, repo, id)
			if tc.invalid {
				if err == nil {
					s.Close()
					t.Fatal("invalid checkpoint published")
				}
				if _, err := readSnapshot(home, repo, id); !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return
			}
			requireOK(t, err)
			if s.HasPendingTurn() {
				t.Fatal("replayed interrupted work")
			}
			requireOK(t, s.Close())
			after, err := os.ReadFile(filepath.Join(dir, "recovery.json"))
			requireOK(t, err)
			if !bytes.Equal(before, after) {
				t.Fatal("source checkpoint changed")
			}
			report, err := ConvertLegacySessions(home)
			requireOK(t, err)
			if len(report.Skipped) != 0 {
				t.Fatal(report)
			}
			if tc.name == "saved file review" {
				// A reopened snapshot must render the diff without the fx profile.
				requireOK(t, os.RemoveAll(dir))
			} else if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("expected verified recovery source cleanup", err)
			}
			s, err = OpenStoredID(home, repo, id)
			requireOK(t, err)
			defer s.Close()
			if tc.name == "saved file review" && !strings.Contains(s.Diff(), "-old\n+new\n") {
				t.Fatalf("missing saved edit in diff: %q", s.Diff())
			}
			d, err := Inspect(home, repo, id, 0)
			requireOK(t, err)
			if len(d.History) != 2 || *d.History[0].Assistant != "first answer" {
				t.Fatal(d)
			}
			last := d.History[1]
			if closed {
				if last.Assistant == nil || *last.Assistant != "committed" {
					t.Fatal(last)
				}
				return
			}
			messages, _, notices := s.EditorTranscript()
			if notices[len(messages)-1] != "Failed" || last.TerminalReason != "failed" {
				t.Fatalf("unfinished recovery status: transcript=%v reason=%q", notices, last.TerminalReason)
			}
			if last.Kind != "interrupted" {
				t.Fatal(last)
			}
			if !tc.partial {
				if last.Call == nil || last.Call.Name != "shell" || last.Assistant != nil {
					t.Fatal(last)
				}
				return
			}
			if last.User.Text != "recovered prompt" || last.Call != nil || last.Assistant == nil || *last.Assistant != "recovered partial" || len(last.Execution.Steering) != 1 || len(last.Execution.Steps) != 1 {
				t.Fatal(last)
			}
			if s.Messages()[2].ChildWorkID != "original-work" || len(s.Operations()) != 1 {
				t.Fatal(s.Messages())
			}
			resultView := last.Execution.Steps[0].Results[0]
			if tc.name == "malformed saved arguments" {
				want := malformedSavedToolOutput("read_file")
				if last.Execution.Steps[0].Calls[0].Arguments != "{}" || resultView.Status != "failure" || resultView.Output != want || resultView.Preview == nil || *resultView.Preview != want {
					t.Fatal(resultView)
				}
				body, err := s.ToolResult(ResultHandle(want))
				requireOK(t, err)
				if body != want {
					t.Fatal(body)
				}
				return
			}
			if resultView.Output != savedBody || resultView.Preview == nil || *resultView.Preview != savedBody[:4095] {
				t.Fatal("restored result lost its full body or split a UTF-8 preview")
			}
			body, err := s.ToolResult(ResultHandle(savedBody))
			requireOK(t, err)
			if body != savedBody {
				t.Fatal(body)
			}
			requireOK(t, s.Append(model.Message{Role: "user", Content: "continue review"}))
			raw, err := json.Marshal(s.ContextMessages())
			requireOK(t, err)
			if strings.Contains(string(raw), "journal prompt") || !strings.Contains(string(raw), "saved body") {
				t.Fatal(string(raw))
			}
		})
	}
}
