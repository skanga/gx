package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoverV3ManifestBoundary(t *testing.T) {
	type obj = map[string]any
	const id = "old-journal"
	gen := strings.Repeat("a", 32)
	for _, test := range []string{"valid", "wrong generation", "wrong turn count", "cut frame", "wrong model", "null speed", "missing field", "invalid first frame", "missing journal"} {
		t.Run(test, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(home, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			encode := func(v any) []byte { t.Helper(); b, err := json.Marshal(v); requireOK(t, err); return b }
			write := func(name string, b []byte) { t.Helper(); requireOK(t, os.WriteFile(filepath.Join(dir, name), b, 0600)) }
			pref := obj{"model": "test/model", "effort": "auto", "fast_mode": false}
			var journal bytes.Buffer
			frame := func(seq int, kind string, p obj) {
				journal.Write(encode(obj{"schema_version": 1, "seq": seq, "event_id": strings.Repeat(string(rune('a'+seq)), 32), "log_generation": gen, "timestamp_ms": seq, "kind": kind, "payload": p}))
				journal.WriteByte('\n')
			}
			frame(1, "session_started", obj{"id": id, "created_at_ms": 1, "origin_workspace_root": repo, "workspace_root": repo, "conversation_language": "en", "preferences": pref})
			first := journal.Len()
			frame(2, "history_turn_committed", obj{"conversation_language": "en", "total_input_tokens": 4, "total_output_tokens": 2, "turn": obj{"kind": "assistant", "user": obj{"text": "saved", "images": []any{}}, "assistant": "answer"}})
			m := obj{"schema_version": 3, "storage_format": "event_log_v1", "id": id, "authority_id": gen, "log_generation": gen, "created_at_ms": 1, "updated_at_ms": 2, "origin_workspace_root": repo, "workspace_root": repo, "conversation_language": "en", "history_len": 1, "total_input_tokens": 4, "total_output_tokens": 2, "last_event_seq": 2, "event_log_bytes": journal.Len(), "event_log_stat_fingerprint": strings.Repeat("0", 64), "generation_base_seq": 1, "generation_base_bytes": first, "checkpoint_seq": nil, "checkpoint_sha256": nil, "preferences": pref}
			switch test {
			case "wrong generation":
				m["log_generation"] = strings.Repeat("b", 32)
			case "wrong turn count":
				m["history_len"] = 0
			case "cut frame":
				m["event_log_bytes"] = journal.Len() - 1
			case "wrong model":
				pref["model"] = "another/model"
			case "null speed":
				pref["ultrafast_mode"] = nil
			case "missing field":
				delete(m, "checkpoint_seq")
			case "invalid first frame":
				journal.Bytes()[0] = '!'
			}
			write("session.json", encode(m))
			write("authority.json", encode(obj{"schema_version": 1, "session_id": id, "authority_id": gen, "source": "native_create", "storage_format": "event_log_v1"}))
			// The commit marker is missing. Bytes beyond the manifest belong to an unfinished write.
			journal.WriteString("{torn suffix")
			if test != "missing journal" {
				write("events.jsonl", journal.Bytes())
			}
			if test == "valid" {
				if _, err := OpenStoredID(home, repo, id); !errors.Is(err, ErrSessionUpdating) {
					t.Fatalf("missing commit: %v", err)
				}
			}
			result, err := Recover(home, repo, id)
			if test != "valid" {
				if !errors.Is(err, ErrRecoveryBoundary) || result.RecoveredID != "" {
					t.Fatalf("recover = %+v, %v", result, err)
				}
				return
			}
			requireOK(t, err)
			if result.RecoveredID == id || result.Turns != 1 || result.Status != "recovered" {
				t.Fatal(result)
			}
			src, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
			requireOK(t, err)
			if !bytes.Equal(src, journal.Bytes()) {
				t.Fatal("source bytes changed")
			}
			requireOK(t, os.RemoveAll(dir))
			d, err := Inspect(home, repo, result.RecoveredID, 0)
			requireOK(t, err)
			if len(d.History) != 1 || d.History[0].Assistant == nil || *d.History[0].Assistant != "answer" {
				t.Fatal(d)
			}
		})
	}
}
