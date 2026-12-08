package session

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFXContinuationHistory(t *testing.T) {
	for _, format := range []string{"extends", "running tool", "copy", "superseded", "unrelated", "crash loop", "abandoned extension"} {
		t.Run(format, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "journal12345"
			dir := filepath.Join(root, "sessions", "v2", id)
			requireOK(t, os.MkdirAll(filepath.Join(dir, "blobs"), 0700))
			requireOK(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0600))
			var log strings.Builder
			seq := 0
			appendRecord := func(body string) {
				seq++
				line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, seq, seq, body)
				fmt.Fprintf(&log, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
			}
			ws, _ := json.Marshal(repo)
			appendRecord(fmt.Sprintf(`"kind":"session_created","id":%q,"workspace":%s,"role":"root","host":"app"`, id, ws))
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
			requireOK(t, os.WriteFile(path, []byte(log.String()), 0600))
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
				_, stopped, err := s.ClaimPendingTurn(true, false)
				requireOK(t, err)
				if !stopped {
					t.Fatal("third crash restarted the request")
				}
			}
			raw, err := os.ReadFile(path)
			requireOK(t, err)
			if string(raw) != log.String() {
				t.Fatal("journal changed during import")
			}
		})
	}
}
