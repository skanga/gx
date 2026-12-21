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
		{"exa_search", `{"query":"release notes","allowed_domains":["a","b","c","d"],"blocked_domains":[false]}`, "web_search", "Searching release notes | allowed: a, b, c +1 | blocked: ?"},
		{"parallel_search", `{}`, "web_search", "Searching web"},
		{"perplexity_search", `{"query":"one\ntwo"}`, "web_search", `Searching one\x0atwo`},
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

func TestSavedOutputCommandLabels(t *testing.T) {
	for _, tc := range []struct{ tool, args, want string }{
		{"shell", `{"action":"run","command":"cd . &&  go test /work/repo/pkg"}`, "go test ./pkg"},
		{"monitor", `{"action":"start","command":"cat '/work/repo/a'\r\n  /work/repo2/a"}`, "cat './a' /work/repo2/a"},
		{"shell", `{"action":"stop","command":"ignored"}`, ""},
		{"shell", `{"command":"ignored"}`, ""},
		{"toolbox", `{"run":"shell","arguments":{"action":"run","command":"ls"}}`, ""},
		{"extra_tool", "{}", "extra_tool"},
		{"exa_search", "{}", ""},
	} {
		got := outputSourceLabel(model.Call{Name: tc.tool, Arguments: tc.args}, "/work/repo/")
		if got != tc.want {
			t.Errorf("%s %s: got %q, want %q", tc.tool, tc.args, got, tc.want)
		}
	}
}
