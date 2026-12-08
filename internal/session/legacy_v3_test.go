package session

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestV3CommittedHistory(t *testing.T) {
	const id = "schema-three"
	const gen = "104d7c7df0b17c8b17be1b8c1e072cbf"
	for _, scenario := range []string{"trailing data", "replacement", "bad chunk", "incomplete replacement", "wrong event", "short journal", "cut frame", "generation change", "sequence gap", "pending authority", "unsupported event"} {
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
			event("history_turn_committed", obj{"conversation_language": "en", "total_input_tokens": 4, "total_output_tokens": 3, "turn": turn})
			switch scenario {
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
			if scenario != "trailing data" && scenario != "replacement" {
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
			if len(context) != 2 || context[1].Content != want {
				t.Fatal(context)
			}
		})
	}
}
