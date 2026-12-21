package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenedRecordDescription(t *testing.T) {
	for _, tc := range []struct{ tool, args, kind, target string }{
		{"read_file", `{"path":" src/a.go "}`, "read", "src/a.go"},
		{"shell", `{"request":{"command":"git log"}}`, "run", "git log"},
		{"parallel_search", `{"query":"parser"}`, "search", "parser"},
		{"glob_files", `{"pattern":"*.py"}`, "search", "*.py"},
		{"edit_file", `{"path":"src/b"}`, "edit", "src/b"},
		{"write_file", `{"path":"src/c"}`, "write", "src/c"},
		{"toolbox", `{"run":"web_fetch","arguments":{"url":"https://example.org/"}}`, "fetch", "https://example.org/"},
		{"toolbox", `{"run":"mcp_slack_read_thread","arguments":{"channel":"C1"}}`, "mcp", "mcp_slack_read_thread"},
		{"read_file", `{"path":"` + strings.Repeat("a", 1025) + `"}`, "", ""},
		{"subagent", `{"action":"message","agent":"scout"}`, "", ""},
	} {
		text := "T1 " + tc.tool + ": untrusted index title\nCall ID: test\n\nArguments:\n" + tc.args + "\n\nResult:\nvalue"
		got := DescribeOpenedRecord("t1", text)
		if tc.kind == "" {
			if got != nil {
				t.Fatalf("unexpected record %+v", got)
			}
			continue
		}
		if got == nil || got.Kind != tc.kind || got.Target != tc.target {
			t.Errorf("%s: %+v", tc.tool, got)
		}
	}
}

func TestFXResultNoteFields(t *testing.T) {
	for _, tc := range []struct {
		kind, data string
		valid      bool
	}{
		{"opened_record", `{"call_id":"a","kind":"search","target":"x","future":true}`, true},
		{"opened_record", `{"call_id":"a","kind":"search","target":"x","target":"y"}`, false},
		{"opened_record", `{"call_id":"a","kind":"unknown","target":"x"}`, false},
		{"opened_record", `{"call_id":"a","kind":"read","target":""}`, false},
		{"opened_record", `{"call_id":"a","kind":"read","target":"\ud800"}`, false},
		{"tool_display_output", `{"call_id":"a","display_output":null}`, false},
		{"tool_display_output", `{"call_id":"a","display_output":""}`, false},
		{"tool_display_output", `{"call_id":"a","display_output":"one\ntwo","kind":"ignored"}`, true},
	} {
		if _, ok := readFXCallNote(tc.kind, json.RawMessage(tc.data)); ok != tc.valid {
			t.Errorf("%s: accepted=%t", tc.data, ok)
		}
	}
}

func TestFXRejectsInlinePresentationFields(t *testing.T) {
	const id = "resultFx1234"
	dir := t.TempDir()
	for _, field := range []string{"opened_record", "display_output", "subagent_started"} {
		var log strings.Builder
		for i, body := range []string{
			`"kind":"session_created","id":"resultFx1234","role":"root","workspace":"/repo","host":"ask"`,
			`"kind":"turn_started","turn":1`,
			`"kind":"item","turn":1,"type":"user","data":{"text":"read","images":[]}`,
			`"kind":"item","turn":1,"type":"tool_call","data":{"call_id":"x","tool_name":"read_file","arguments_json":"{}"}`,
			fmt.Sprintf(`"kind":"item","turn":1,"type":"tool_result","data":{"call_id":"x","tool_name":"read_file","status":"success","artifact_ref":"result.txt","stored_bytes":0,"completeness":"complete",%q:null}`, field),
			`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
			`"kind":"turn_committed","turn":1`,
		} {
			line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, body)
			fmt.Fprintf(&log, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(log.String()), 0600))
		if _, err := inspectFXJournal(dir, id, 0); !errors.Is(err, ErrInvalidSessionFormat) {
			t.Errorf("inline %s: %v", field, err)
		}
	}
}
