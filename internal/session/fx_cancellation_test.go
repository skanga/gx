package session

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFXCancellationNoteReader(t *testing.T) {
	for _, data := range []string{`{"call_id":"w","subagents":"a\\b","future":true}`, `{"call_id":"w","subagents":null}`, `{"call_id":"w"}`, `{"call_id":"` + strings.Repeat("x", 256) + `","subagents":"` + strings.Repeat("é", 512) + `"}`} {
		if _, ok := readFXCancellationNote("cancelled_wait", json.RawMessage(data)); !ok {
			t.Errorf("rejected valid note of %d bytes", len(data))
		}
	}
	for _, data := range []string{`{"call_id":"w","subagents":""}`, `{"call_id":"w","subagents":17}`, `{"call_id":"w","subagents":"bad\u007f"}`, `{"call_id":"w","subagents":"\ud800"}`, `{"call_id":"w","subagents":"` + strings.Repeat("é", 513) + `"}`, `{"call_id":"` + strings.Repeat("x", 257) + `"}`, `{"call_id":""}`, `{"call_id":"a","call_id":"b"}`, `{"call_id":"w","subagents":null,"subagents":"a"}`, `{"CALL_ID":"w"}`, `[]`} {
		if _, ok := readFXCancellationNote("cancelled_wait", json.RawMessage(data)); ok {
			t.Errorf("accepted invalid note of %d bytes", len(data))
		}
	}
	if note, ok := readFXCancellationNote("cancelled_command", json.RawMessage(`{"call_id":"cmd","subagents":123}`)); !ok || note.CallID != "cmd" {
		t.Fatal("unknown command fields rejected")
	}
}
