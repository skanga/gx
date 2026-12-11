package session

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestV3CommittedHistory(t *testing.T) {
	const id = "schema-three"
	const gen = "104d7c7df0b17c8b17be1b8c1e072cbf"
	for _, scenario := range []string{"trailing data", "committed execution", "toolbox", "non-UTF-8 prompt", "replacement", "bad chunk", "incomplete replacement", "wrong event", "short journal", "cut frame", "generation change", "sequence gap", "pending authority", "unsupported event"} {
		t.Run(scenario, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(home, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			type obj = map[string]any
			encode := func(v any) []byte { t.Helper(); b, err := json.Marshal(v); requireOK(t, err); return b }
			put := func(name string, b []byte) { t.Helper(); requireOK(t, os.WriteFile(filepath.Join(dir, name), b, 0600)) }
			put("authority.json", encode(obj{"schema_version": 1, "session_id": id, "authority_id": gen, "source": "native_create", "storage_format": "event_log_v1"}))
			put("session.json", encode(obj{"schema_version": 3, "id": id, "workspace_root": "stale", "history_len": 55}))
			put("display.json", encode(obj{"schema_version": 1, "title": "Saved title", "preview": "Saved preview"}))
			pref := obj{"model": "test/model", "fast_mode": true, "effort": "auto"}
			var journal bytes.Buffer
			seq := 0
			event := func(kind string, p obj) {
				seq++
				g := gen
				n := seq
				if seq == 2 && scenario == "generation change" {
					g = strings.Repeat("b", 32)
				}
				if seq == 2 && scenario == "sequence gap" {
					n++
				}
				journal.Write(encode(obj{"schema_version": 1, "log_generation": g, "event_id": fmt.Sprintf("%032x", seq), "seq": n, "timestamp_ms": seq, "kind": kind, "payload": p}))
				journal.WriteByte('\n')
			}
			event("session_started", obj{"id": id, "origin_workspace_root": repo, "workspace_root": repo + ".old", "created_at_ms": 1, "conversation_language": "en", "preferences": pref})
			event("workspace_rebound", obj{"previous_workspace_root": repo + ".old", "workspace_root": repo})
			event("preferences_changed", obj{"model": "new/model"})
			turn := obj{"kind": "assistant", "user": obj{"text": "question", "images": []any{}}, "assistant": "answer"}
			if scenario == "committed execution" {
				turn["execution"] = obj{"schema_version": 10, "tool_steps": []obj{}, "files": []obj{},
					"steering": []obj{{"text": "use integers", "assistant_prefix": nil, "after_tool_step_count": 0}}, "turn_summary": nil}
			}
			if scenario == "toolbox" {
				turn["execution"] = obj{"schema_version": 14, "tool_steps": []obj{}, "files": []obj{}, "turn_summary": nil, "steering": []obj{}, "context_notes": []obj{}, "runtime_context": nil, "toolbox_menu": obj{"text": obj{"encoding": "base64", "data": "c2F2ZWQ="}, "entries_hash": uint64(1<<63 + 5)}, "toolbox_noted": nil, "turn_effort": "high", "effort_update": nil}
			}
			event("history_turn_committed", obj{"conversation_language": "en", "total_input_tokens": 4, "total_output_tokens": 3, "turn": turn})
			switch scenario {
			case "non-UTF-8 prompt":
				turn["user"] = obj{"text": json.RawMessage(`{"encoding":"base64","data":"YmFk/3RhaWw="}`), "images": []any{}}
				event("history_turn_committed", obj{"conversation_language": "en", "total_input_tokens": 8, "total_output_tokens": 5, "turn": turn})
			case "replacement", "bad chunk", "incomplete replacement":
				turn["assistant"] = "replacement answer"
				state := encode(obj{"id": id, "workspace_root": repo, "origin_workspace_root": repo, "created_at_ms": 1, "updated_at_ms": 7, "conversation_language": "en", "preferences": pref, "history": []obj{turn}, "total_input_tokens": 6, "total_output_tokens": 5, "context_history_start": 0})
				sum := v3Digest(state)
				event("state_replacement_started", obj{"replacement_id": gen, "reason": "compaction", "encoded_bytes": len(state), "sha256": sum, "chunk_count": 1})
				hash := sum
				if scenario == "bad chunk" {
					hash = strings.Repeat("0", 64)
				}
				event("state_replacement_chunk", obj{"replacement_id": gen, "chunk_index": 0, "raw_bytes": len(state), "chunk_sha256": hash, "base64": base64.StdEncoding.EncodeToString(state)})
				if scenario != "incomplete replacement" {
					event("state_replacement_committed", obj{"replacement_id": gen, "encoded_bytes": len(state), "sha256": sum, "chunk_count": 1})
				}
			case "pending authority":
				put("authority.pending.json", []byte("{}"))
			case "unsupported event":
				event("future_event", obj{})
			}
			end := journal.Len()
			if scenario == "short journal" {
				end += 1000
			}
			if scenario == "cut frame" {
				end--
			}
			last := fmt.Sprintf("%032x", seq)
			if scenario == "wrong event" {
				last = gen
			}
			put("commit."+gen+".json", encode(obj{"schema_version": 1, "session_id": id, "log_generation": gen, "through_event_id": last, "through_seq": seq, "through_event_log_bytes": end}))
			journal.WriteString("{incomplete tail")
			put("events.jsonl", journal.Bytes())
			d, err := Inspect(home, repo, id, 0)
			if scenario == "non-UTF-8 prompt" {
				requireOK(t, err)
				if len(d.History) != 2 || d.History[1].User.Text != "bad\xfftail" {
					t.Fatalf("lost original prompt in %#v", d.History)
				}
				rendered, err := json.Marshal(d)
				requireOK(t, err)
				if !bytes.Contains(rendered, []byte(`"text":"`+"bad\xfftail"+`"`)) {
					t.Fatalf("lost original bytes in %q", rendered)
				}
				report, err := ConvertLegacySessions(home)
				requireOK(t, err)
				if report.Converted != 0 || report.Unreadable != 1 || len(report.Skipped) != 1 || report.Skipped[0].Reason != "events.jsonl turn 2 has a prompt that is not valid UTF-8, which the current format can't keep" {
					t.Fatal(report)
				}
				if _, err := Recover(home, repo, id); !errors.Is(err, ErrInvalidSessionFormat) {
					t.Fatalf("recover: %v", err)
				}
				if _, err := OpenStoredID(home, repo, id); !errors.Is(err, ErrInvalidSessionFormat) {
					t.Fatal(err)
				}
				if _, err := openSnapshot(home, repo, id); !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				body, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
				requireOK(t, err)
				if !bytes.Equal(body, journal.Bytes()) {
					t.Fatal("source journal changed")
				}
				return
			}
			if scenario != "trailing data" && scenario != "replacement" && scenario != "committed execution" && scenario != "toolbox" {
				if err == nil {
					t.Fatal("inspected invalid history")
				}
				if _, err = OpenStoredID(home, repo, id); err == nil {
					t.Fatal("imported invalid history")
				}
				if _, err = openSnapshot(home, repo, id); !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return
			}
			requireOK(t, err)
			want, wantModel := "answer", "new/model"
			if scenario == "replacement" {
				want, wantModel = "replacement answer", "test/model"
			}
			if len(d.History) != 1 || d.History[0].Assistant == nil || *d.History[0].Assistant != want || d.Updated != int64(seq) {
				t.Fatal(d)
			}
			row, err := LatestSummary(home, repo)
			requireOK(t, err)
			if row.Title != "Saved title" || row.Preview == nil || *row.Preview != "Saved preview" {
				t.Fatal(row)
			}
			s, err := OpenStoredID(home, repo, id)
			requireOK(t, err)
			if s.state.Model == nil || s.state.Model.ID != wantModel {
				t.Fatal(s.state.Model)
			}
			requireOK(t, s.Close())
			requireOK(t, os.RemoveAll(dir))
			row, err = LatestSummary(home, repo)
			requireOK(t, err)
			if row.Title != "question" || row.Preview != nil {
				t.Fatal(row)
			}
			s, err = OpenStoredID(home, repo, id)
			requireOK(t, err)
			defer s.Close()
			context := s.ContextMessages()
			if scenario == "toolbox" {
				menu, ok := s.SavedToolboxText()
				if !ok || menu != "saved" || s.Messages()[0].ToolboxMenu.EntriesHash != 1<<63+5 || s.Messages()[0].TurnEffort != "high" {
					t.Fatal(s.Messages())
				}
			}
			if scenario == "committed execution" {
				if len(context) != 3 || !strings.Contains(context[1].Content, "use integers") || context[2].Content != want {
					t.Fatal(context)
				}
			} else if len(context) != 2 || context[1].Content != want {
				t.Fatal(context)
			}
		})
	}
}

func TestV3RecoveryCheckpointLifecycle(t *testing.T) {
	type obj = map[string]any
	encode := func(v any) json.RawMessage { t.Helper(); b, err := json.Marshal(v); requireOK(t, err); return b }
	checkpoint := obj{"version": 2, "turn_id": 1, "user": obj{"text": "resume question", "images": []any{}}, "assistant_source": "saved partial", "execution": obj{"schema_version": 3, "tool_steps": []any{}, "files": []any{}}, "cause": "response_interrupted", "action": "continuing_response", "tool_state": "uncertain", "requested_fast_mode": false, "fast_mode": false, "max_provider_attempts": 3, "consumed_provider_attempts": 0, "outstanding_reservation": false, "route_identity": obj{"connection_id": "vercel", "adapter_kind": "vercel_ai_gateway", "permission_review_model_id": "review"}, "route_model": "test/model", "delivery": "possibly_sent"}
	step := obj{"assistant": "checking", "tool_calls": []obj{{"id": "a", "name": "read_file", "arguments_json": "{}", "provider_result": nil}}, "tool_results": []obj{{"tool_call_id": "a", "tool_name": "read_file", "status": "success", "output": "body", "output_handle": nil, "preview": nil, "output_bytes": 4, "stored_output_bytes": 4, "truncated": false, "provider_native": false, "created_at_ms": 1, "permission_feedback": []any{}, "committed_file_presentation": nil, "command_output_replay": nil, "command_process_presentation": nil}}}
	checkpoint["execution"].(obj)["tool_steps"] = []obj{step}
	for _, last := range []string{"archived", "empty partial", "continuable", "cleared", "committed", "exhausted reservation", "malformed"} {
		t.Run(last, func(t *testing.T) {
			h := legacyHeader{Version: 3, ID: "recovery", Origin: "/workspace", Workspace: "/workspace"}
			if err := h.setV3Recovery(encode(checkpoint)); err != nil {
				t.Fatal(err)
			}
			switch last {
			case "empty partial":
				c := maps.Clone(checkpoint)
				c["assistant_source"] = ""
				requireOK(t, h.setV3Recovery(encode(c)))
			case "continuable":
				c := maps.Clone(checkpoint)
				for _, name := range []string{"route_identity", "route_model", "delivery"} {
					delete(c, name)
				}
				c["authority"] = obj{"provider": "gateway", "model": "test/model", "credential_source": nil, "credential_identity": nil}
				requireOK(t, h.setV3Recovery(encode(c)))
			case "cleared":
				requireOK(t, h.applyV3Frame(v3Frame{Kind: "recovery_checkpoint_cleared", Payload: encode(obj{})}))
			case "committed":
				requireOK(t, h.applyV3Frame(v3Frame{Kind: "history_turn_committed", Payload: encode(obj{"turn": obj{"kind": "assistant", "user": obj{"text": "finished", "images": []any{}}, "assistant": "done"}, "conversation_language": "en", "total_input_tokens": 1, "total_output_tokens": 1})}))
			case "exhausted reservation":
				c := maps.Clone(checkpoint)
				c["consumed_provider_attempts"] = 3
				c["outstanding_reservation"] = true
				if h.setV3Recovery(encode(c)) == nil {
					t.Fatal("accepted reservation beyond retry limit")
				}
				return
			case "malformed":
				c := maps.Clone(checkpoint)
				c["user"] = nil
				if h.setV3Recovery(encode(c)) == nil {
					t.Fatal("accepted malformed checkpoint")
				}
				return
			}
			archived := last == "archived" || last == "empty partial"
			if (h.archivedRecovery != nil) != archived {
				t.Fatal(h.archivedRecovery)
			}
			if !archived {
				return
			}
			var detail Detail
			inspect := fxDetailEvents(&detail, "events.jsonl")
			requireOK(t, h.readInlineTurns(false, func(_ int64, k string, v json.RawMessage) error { return inspect(0, k, v) }))
			if len(detail.History) != 1 {
				t.Fatal(detail.History)
			}
			turn := detail.History[0]
			if turn.Kind != "interrupted" || turn.User.Text != "resume question" || (turn.Assistant == nil) != (last == "empty partial") {
				t.Fatal(turn)
			}
			result := turn.Execution.Steps[0].Results[0]
			if result.Handle != "" || result.Preview != nil || result.Output != "body" {
				t.Fatal(result)
			}
			state := snapshot{}
			s := &Session{}
			requireOK(t, s.replayLegacyTurns(&state, fxArtifacts{}, restoreLegacyImages, func(emit legacyEventSink) error { return h.readInlineTurns(true, emit) }))
			if !state.Interrupted || len(state.Operations) != 1 {
				t.Fatal(state)
			}
			s.state = state
			const handle = "result-read_file-ca978112ca1bbdca-230d8358dc8e8890.txt"
			body, err := s.ToolResult(handle)
			requireOK(t, err)
			if body != "body" || !strings.Contains(state.Operations[0].Legacy.Output, handle) {
				t.Fatal(state.Operations[0])
			}
		})
	}
}
