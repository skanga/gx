package acp

import (
	"testing"

	"gx/internal/model"
)

func TestToolCardActions(t *testing.T) {
	for _, tc := range []struct{ tool, args, name, title string }{
		{"shell", `{"action":"interact","chars":""}`, "shell", "Waiting for"},
		{"shell", `{"action":"interact","chars":"\n"}`, "shell", "Sending input to"},
		{"toolbox", `{"run":"shell","arguments":"{\"action\":\"stop\"}"}`, "shell", "Stopping"},
		{"monitor", `{"action":"list"}`, "monitor", "Listing"},
		{"toolbox", `{"open":"test","offset":1}`, "toolbox", "Reading skill resource"},
		{"toolbox", `{"open":"test","offset":-1}`, "toolbox", "Using"},
		{"toolbox", `{"run":"extra_tool","arguments":{}}`, "extra_tool", "extra_tool"},
		{"subagent", `{"request":{"action":"message","agent":"scout","message":"check\n tests"}}`, "subagent", "scout · check tests"},
		{"subagent", `{"action":"close","agents":["a","b"]}`, "subagent", "closed a, b"},
		{"read_tool_result", `{"request":{"handle":"m02"}}`, "read_tool_result", "Opening earlier turn M02"},
		{"read_tool_result", `{"search":["why"]}`, "read_tool_result", "Searching earlier conversation"},
		{"read_tool_result", `{"handle":"fx-command-replay-x.bin","query":"fail"}`, "read_tool_result", `Searching command output for "fail"`},
		{"read_tool_result", `{"handle":"image-result-any","query":"fail"}`, "read_tool_result", "Reloading saved images"},
	} {
		card := toolUpdate(model.Call{ID: "original", Name: tc.tool, Arguments: tc.args}, "started", "")
		if card["name"] != tc.name || card["title"] != tc.title || card["toolCallId"] != "original" {
			t.Errorf("%s %s: %#v", tc.tool, tc.args, card)
		}
	}
}
