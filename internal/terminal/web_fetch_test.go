package terminal

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
)

func fetchCall(raw string) model.Call {
	args, _ := json.Marshal(map[string]string{"url": raw})
	return model.Call{Name: "web_fetch", Arguments: string(args)}
}

func TestFetchDisplayTargets(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		{"https://user:secret@docs.example.test/topic/?tab=1#ref", "topic · docs.example.test"},
		{"https://[::1]:8443/", "[::1]:8443"},
		{"https://user:secret@/topic", "https://[redacted]@/topic"},
		{"https://user:pa/ss@docs.test/x", "https://[redacted]@docs.test/x"},
		{"https://host.test:not:a:port/topic", "https://host.test:[redacted]/topic"},
		{"ftp://user:pwd@host.test/x?%74oken=private&sort=new#list", "ftp://[redacted]@host.test/x?%74oken=[redacted]&sort=new#list"},
		{"https://evil.test\\@example.com/spoof", "https://[redacted]@example.com/spoof"},
		{"file://srv/share/x", "file://srv/share/x"},
		{"https://docs.test/a\x1b[31mred", "a\\x1b[31mred · docs.test"},
	} {
		host, path := fetchPage(fetchCall(tc.url).Arguments)
		if row := fetchRow(host, path, "error"); row != "Couldn't fetch "+tc.want {
			t.Errorf("%q: %s", tc.url, row)
		}
	}
}

func TestFetchGroupReflow(t *testing.T) {
	var group toolGroup
	const host = "agentclientprotocol.com"
	for _, name := range []string{"overview", "initialization", "prompt-turn", "slash-commands"} {
		group.add(fetchCall("https://"+host+"/protocol/v1/"+name), "", "completed", "", nil)
	}
	render := group.webLayout(group.text(false), nil)
	for width, names := range map[int]string{120: "overview, initialization, prompt-turn, slash-commands", 72: "+2, prompt-turn, slash-commands", 60: "+3, slash-commands"} {
		if got := strings.TrimSpace(render(width)); got != "● Fetched "+names+" · "+host {
			t.Errorf("%d: %s", width, got)
		}
	}
	group.add(fetchCall("https://"+host+"/protocol/v2/prompt-turn"), "", "completed", "", nil)
	if got := group.text(false); !strings.Contains(got, "v1/prompt-turn, slash-commands, v2/prompt-turn") {
		t.Fatal(got)
	}
	group.add(fetchCall("https://second.example/install"), "", "completed", "", nil)
	if !strings.HasPrefix(group.text(false), "● Read web pages\n├ Fetched") {
		t.Fatal(group.text(false))
	}
	if got := render(60); strings.Contains(got, "v2/") {
		t.Fatal("reflow changed an earlier transcript entry", got)
	}
}
