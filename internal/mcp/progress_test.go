package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestToolProgressOnSubscriptionStream(t *testing.T) {
	var client rpcClient
	var notes []string
	send := func(params string) {
		t.Helper()
		if client.observe(map[string]json.RawMessage{"jsonrpc": json.RawMessage(`"2.0"`), "method": json.RawMessage(`"notifications/progress"`), "params": json.RawMessage(params)}) {
			t.Fatal("tool progress closed the subscription stream")
		}
	}
	finish := client.watchProgress(19, func(n progressNote) { notes = append(notes, n.text()) })
	send(`{"progressToken":"19","progress":9,"message":"wrong token type"}`)
	send(`{"progressToken":19,"progress":null}`)
	send(`{"progressToken":19,"progress":1.25,"total":"unknown"}`)
	finish()
	if len(notes) != 1 || notes[0] != "MCP progress 1.25" {
		t.Fatal(notes)
	}

	finish = client.watchProgress(20, func(n progressNote) { notes = append(notes, n.text()) })
	prefix := strings.Repeat("a", 159)
	send(`{"progressToken":20,"progress":1,"message":"` + prefix + strings.Repeat("é", 1000) + `"}`)
	finish()
	send(`{"progressToken":20,"progress":2,"message":"late"}`)
	if len(notes) != 2 || notes[1] != prefix+"..." {
		t.Fatal(notes)
	}
}
