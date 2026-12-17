package session

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestFXRunningMarkerAtInterruption(t *testing.T) {
	recorded := InspectCall{ID: "recorded", Name: "shell", Arguments: "{}"}
	pending := InspectCall{ID: "pending", Name: "shell", Arguments: "{}"}
	step := InspectStep{Calls: []InspectCall{recorded}}
	running := InspectStep{Calls: []InspectCall{recorded, pending}}
	var state snapshot
	resumeFXTurn(&state, &model.Message{Role: "user"}, nil, nil, step, running, true)
	if len(state.Operations) != 2 {
		t.Fatalf("expected one receipt per call, got %d", len(state.Operations))
	}
	for i, want := range []InspectCall{recorded, pending} {
		op := state.Operations[i]
		if op.Call.ID != want.ID || op.Legacy == nil || op.Legacy.RunningAtInterruption != (want.ID == pending.ID) {
			t.Fatalf("unexpected interruption receipt for %s: %+v", want.ID, op)
		}
	}
}

func TestFXContinuationHistory(t *testing.T) {
	for _, format := range []string{"extends", "running tool", "copy", "superseded", "unrelated", "crash loop", "abandoned extension"} {
		t.Run(format, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "journal12345"
			dir := filepath.Join(root, "sessions", "v2", id)
			requireOK(t, os.MkdirAll(filepath.Join(dir, "blobs"), 0700))
			requireOK(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0600))
			var records []string
			appendRecord := func(body string) { records = append(records, body) }
			ws, _ := json.Marshal(repo)
			appendRecord(fmt.Sprintf(`"kind":"session_created","id":%q,"workspace":%s,"role":"root","host":"app"`, id, ws))
			appendRecord(`"kind":"set","key":"prefs","value":{"model":"fixture","effort":"auto","fast_mode":false}`)
			turn := 0
			start := func() { turn++; appendRecord(fmt.Sprintf(`"kind":"turn_started","turn":%d`, turn)) }
			item := func(kind, data string) {
				appendRecord(fmt.Sprintf(`"kind":"item","turn":%d,"type":%q,"data":%s`, turn, kind, data))
			}
			stop := func() { appendRecord(fmt.Sprintf(`"kind":"turn_interrupted","turn":%d,"reason":"crash"`, turn)) }
			work := func(call string) {
				data := "saved " + call
				digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
				requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), []byte(data), 0600))
				item("tool_call", fmt.Sprintf(`{"call_id":%q,"tool_name":"shell","arguments_json":"{}"}`, call))
				item("tool_result", fmt.Sprintf(`{"call_id":%q,"tool_name":"shell","status":"success","artifact_ref":"result-%s.txt","stored_bytes":%d,"completeness":"complete"}`, call, digest, len(data)))
			}
			const prompt = `{"text":"fix","images":[]}`
			start()
			item("user", prompt)
			work("first")
			if format == "running tool" {
				item("assistant_running", `{"text":"checking"}`)
				item("tool_running", `{"call_id":"unfinished","tool_name":"shell","arguments_json":"{}"}`)
			}
			stop()
			beforeContinuation := len(records)
			start()
			item("turn_continued", fmt.Sprintf(`{"extends":%t,"crashes":2}`, format != "copy"))
			if format == "unrelated" {
				item("user", `{"text":"different","images":[]}`)
			} else {
				item("user", prompt)
			}
			if format == "copy" {
				work("first")
			}
			work("second")
			item("steering", `{"text":"verify"}`)
			switch format {
			case "superseded":
				item("superseded", "{}")
				stop()
			case "crash loop":
				stop()
			case "abandoned extension":
			default:
				item("assistant", `{"text":"done"}`)
				item("turn_end", `{"files":[]}`)
				appendRecord(fmt.Sprintf(`"kind":"turn_committed","turn":%d`, turn))
			}
			path := filepath.Join(dir, "log.jsonl")
			writeJournal := func(bodies []string) string {
				t.Helper()
				var log strings.Builder
				for i, body := range bodies {
					line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, body)
					fmt.Fprintf(&log, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
				}
				requireOK(t, os.WriteFile(path, []byte(log.String()), 0600))
				return log.String()
			}
			original := writeJournal(records)
			d, err := Inspect(root, repo, id, 0)
			requireOK(t, err)
			want := 1
			if format == "unrelated" {
				want = 2
			}
			if len(d.History) != want {
				t.Fatalf("history: %+v", d)
			}
			steps := 2
			if format == "running tool" {
				steps++
			}
			if format == "superseded" || format == "abandoned extension" || format == "unrelated" {
				steps = 1
			}
			e := d.History[want-1].Execution
			if e == nil || len(e.Steps) != steps {
				t.Fatalf("steps: %+v", e)
			}
			if format == "extends" || format == "copy" || format == "crash loop" {
				if len(e.Steering) != 1 || e.Steering[0].After != 2 || e.Steps[0].Calls[0].ID != "first" || e.Steps[1].Calls[0].ID != "second" {
					t.Fatalf("continued execution: %+v", e)
				}
			}
			if format == "running tool" {
				failed := e.Steps[1]
				if failed.Assistant == nil || *failed.Assistant != "checking" || len(failed.Results) != 1 || failed.Results[0].Status != "failure" || e.Steering[0].After != 3 {
					t.Fatalf("running step: %+v", failed)
				}
			}
			fork, err := ForkID(root, repo, id)
			requireOK(t, err)
			forked, err := Inspect(root, repo, fork.ForkID, 0)
			requireOK(t, err)
			if len(forked.History) != want || len(forked.History[want-1].Execution.Steps) != steps {
				t.Fatalf("forked history: %+v", forked)
			}
			// Insert a compaction while fx is holding the first attempt.
			writeJournal(slices.Insert(slices.Clone(records), beforeContinuation, `"kind":"compacted","data":{"summary":"earlier work","removed_turn_count":7,"compaction_count":9}`))
			compacted, err := Inspect(root, repo, id, 0)
			requireOK(t, err)
			index := 0
			if format == "unrelated" || format == "superseded" || format == "abandoned extension" {
				index = 1
			}
			if len(compacted.History) != want+1 {
				t.Fatalf("compacted history: %+v", compacted)
			}
			mark := compacted.History[index].CompactedSummary
			if mark == nil || mark.Summary != "earlier work" || mark.Removed != index || mark.Compactions != 1 {
				t.Fatalf("archive position %d: %+v", index, mark)
			}
			requireOK(t, os.WriteFile(path, []byte(original), 0600))
			s, err := OpenID(root, repo, id)
			requireOK(t, err)
			defer s.Close()
			counts := map[string]int{}
			for _, m := range s.Messages() {
				if m.Role == "tool" {
					counts[m.Content]++
				}
			}
			if counts["saved first"] != 1 || (counts["saved second"] == 1) != (format != "superseded") {
				t.Fatalf("provider tool results: %v", counts)
			}
			if format == "crash loop" {
				_, stopped, err := s.ClaimPendingTurn(PendingTurnClaim{Interactive: true})
				requireOK(t, err)
				if !stopped {
					t.Fatal("third crash restarted the request")
				}
			}
			raw, err := os.ReadFile(path)
			requireOK(t, err)
			if string(raw) != original {
				t.Fatal("journal changed during import")
			}
		})
	}
}
