package terminal

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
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

func TestFetchCancelledReplay(t *testing.T) {
	for _, tc := range []struct{ url, label string }{
		{"https://user:secret@docs.example.test/topic?token=private", "topic · docs.example.test"},
		{"https://user:secret@/docs", "https://[redacted]@/docs"},
	} {
		call := fetchCall(tc.url)
		call.ID = "fetch"
		var group toolGroup
		group.add(call, "", "cancelled", "aborted by user", nil)
		got := group.text(false)
		want := "Cancelled " + tc.label
		if !strings.HasPrefix(got, "● "+want+"\n") || strings.Count(got, "▪ "+want+cancellationFollowUp) != 1 {
			t.Errorf("cancelled row: %q", got)
		}
		s := session.NewEphemeral(t.TempDir())
		for _, err := range []error{
			s.Append(model.Message{Role: "user", Content: "Fetch the docs"}),
			s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}),
			s.Start(call, "approved"),
			s.Finish(call.ID, "cancelled", "aborted by user", nil),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, raw := range []bool{true, false} {
			var out strings.Builder
			term := Terminal{Agent: &agent.Agent{Session: s}, Out: &out, raw: raw}
			term.transcript()
			if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "private") {
				t.Errorf("replay: %q", out.String())
			}
		}
		msgs := []model.Message{{Role: "assistant", Calls: []model.Call{call}}, {Role: "tool", ToolCallID: call.ID, Content: "aborted by user"}}
		ops := []session.Operation{{Call: call, Status: "cancelled", Result: "aborted by user"}}
		var full strings.Builder
		for _, entry := range transcriptEntries(msgs, ops) {
			full.WriteString(entry.text)
		}
		if !strings.Contains(full.String(), want) || strings.Contains(full.String(), "secret") || strings.Contains(full.String(), "private") {
			t.Errorf("expanded row: %q", full.String())
		}
	}
}

func TestFetchRunningGroup(t *testing.T) {
	var out strings.Builder
	term := Terminal{raw: true, Out: &out}
	term.group.add(fetchCall("https://docs.example.test/v1/setup"), "", "completed", "", nil)
	next := fetchCall("https://docs.example.test/v2/setup")
	term.observeTool(next, "", "started", "", nil, true)
	if !strings.Contains(out.String(), "● Fetching v1/setup, v2/setup · docs.example.test") {
		t.Fatalf("running: %q", out.String())
	}
	if got := term.group.text(false); got != "● Fetched setup · docs.example.test\n" {
		t.Fatalf("preview changed completed calls: %q", got)
	}
	preview := term.display.entries[0].render
	term.observeTool(next, "", "completed", "", nil, true)
	if got := preview(120); !strings.Contains(got, "Fetching v1/setup, v2/setup") {
		t.Fatal(got)
	}
	if got := term.group.text(false); got != "● Fetched v1/setup, v2/setup · docs.example.test\n" {
		t.Fatal(got)
	}
}

func TestFetchTurnEndingReplay(t *testing.T) {
	const failure = `{"error":{"message":"web_fetch received non-success HTTP status","details":{"status":404,"body_preview":"private response"}}}`
	for _, later := range []bool{false, true} {
		s := session.NewEphemeral(t.TempDir())
		call := fetchCall("https://example.org/docs?token=private")
		call.ID = "first"
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		check(s.Append(model.Message{Role: "user", Content: "read docs"}))
		check(s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
		check(s.Start(call, "approved"))
		check(s.Finish(call.ID, "error", failure, nil))
		if later {
			call.ID = "next"
			check(s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
			check(s.Start(call, "approved"))
			check(s.Finish(call.ID, "completed", "ok", nil))
		}
		check(s.Append(model.Message{Role: "assistant", Content: "finished", TurnSummary: &model.TurnSummary{}}))
		var out strings.Builder
		term := Terminal{Agent: &agent.Agent{Session: s}, Out: &out, raw: true, Host: &HostTerminal{Size: func() (int, int) { return 120, 30 }}}
		term.transcript()
		if strings.Contains(out.String(), "private") || strings.Contains(out.String(), "Couldn't fetch docs · example.org · web_fetch target returned HTTP 404") == later {
			t.Errorf("later=%v: %q", later, out.String())
		}
	}
}

func TestFetchTurnEndingLive(t *testing.T) {
	for _, later := range []bool{false, true} {
		var out strings.Builder
		term := Terminal{raw: true, Out: &out}
		term.display.width, term.display.height = 100, 24
		call := fetchCall("https://example.org/docs")
		term.observeTool(call, "", "error", `{"error":"web_fetch transport failed. Retry later."}`, nil, true)
		term.print("assistant> finished\n")
		if strings.Contains(out.String(), "transport failed") {
			t.Fatal("live reason shown before turn ended")
		}
		if later {
			term.observeTool(call, "", "completed", "ok", nil, true)
		}
		term.finishToolTurn()
		got := term.display.entries[0].shown
		if strings.Contains(got, "web_fetch transport failed") == later || strings.Contains(got, "Retry later") || !strings.Contains(term.display.entries[1].shown, "finished") {
			t.Fatalf("later=%v, got %q", later, got)
		}
	}
}
