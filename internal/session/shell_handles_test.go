package session

import (
	"testing"

	"gx/internal/model"
)

func TestMissingShellHandle(t *testing.T) {
	known := func(id string) bool { return id == "shell-1" }
	for _, tc := range []struct {
		name    string
		msg     model.Message
		missing bool
	}{
		{"raw", model.Message{Role: "tool", Content: `{"session_id":"shell-A_2-6"}`}, true},
		{"escaped replay", model.Message{Role: "tool", Content: `{"result":"{\"session_id\":\"shell-2\"}"}`}, true},
		{"interrupted call", model.Message{Role: "assistant", Calls: []model.Call{{Arguments: `{"session_id": "shell-2"}`}}}, true},
		{"mixed", model.Message{Role: "tool", Content: `[{"session_id":"shell-1"},{"session_id":"shell-2"}]`}, true},
		{"retained", model.Message{Role: "tool", Content: `{"session_id":"shell-1"}`}, false},
		{"user example", model.Message{Role: "user", Content: `{"session_id":"shell-2"}`}, false},
		{"empty", model.Message{Role: "tool", Content: `{"session_id":"shell-"}`}, false},
	} {
		if got := missingShellHandle([]model.Message{tc.msg}, known); got != tc.missing {
			t.Errorf("%s: missing = %v", tc.name, got)
		}
	}
}
