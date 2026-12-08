package terminal

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/session"
)

func TestFXCancellationTranscriptAfterImportAndFork(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "cancelFx1234"
	dir := filepath.Join(root, "sessions", "v2", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var journal strings.Builder
	table := crc32.MakeTable(crc32.Castagnoli)
	seq := 0
	write := func(record string) {
		seq++
		line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, seq, seq, record)
		fmt.Fprintf(&journal, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), table))
	}
	write(fmt.Sprintf(`"kind":"session_created","id":%q,"workspace":%q,"role":"root","host":"app"`, id, repo))
	for i, tc := range []struct{ tool, args, kind, data string }{
		{"shell", `{"command":"sleep 30"}`, "cancelled_command", `{"call_id":"c1","future":true}`},
		{"subagent", `{"action":"wait"}`, "cancelled_wait", `{"call_id":"c2","subagents":"lander, scout"}`},
		{"subagent", `{"action":"wait"}`, "cancelled_wait", `{"call_id":"c3"}`},
		{"subagent", `{"action":"wait"}`, "cancelled_wait", `{"call_id":"other","subagents":"wrong agent"}`},
		{"shell", `{"command":"unmatched command"}`, "cancelled_command", `{"call_id":"other"}`},
		{"toolbox", `{"run":"shell","arguments":{"command":"wrapped command"}}`, "cancelled_command", `{"call_id":"c6"}`},
	} {
		n := i + 1
		item := func(kind, data string) {
			write(fmt.Sprintf(`"kind":"item","turn":%d,"type":%q,"data":%s`, n, kind, data))
		}
		write(fmt.Sprintf(`"kind":"turn_started","turn":%d`, n))
		item("user", `{"text":"check","images":[]}`)
		args, _ := json.Marshal(tc.args)
		item("tool_call", fmt.Sprintf(`{"call_id":"c%d","tool_name":%q,"arguments_json":%s}`, n, tc.tool, args))
		item(tc.kind, tc.data)
		if n == 2 {
			item(tc.kind, `{"call_id":"c2","subagents":"bad\u001bname"}`)
			item(tc.kind, `{"$blob":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
		}
		item("interruption", `{"reason":"cancelled","files":[]}`)
		write(fmt.Sprintf(`"kind":"turn_interrupted","turn":%d,"reason":"cancelled"`, n))
	}
	if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(journal.String()), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(key string) {
		t.Helper()
		s, err := session.OpenID(root, repo, key)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var short, full strings.Builder
		term := Terminal{Agent: &agent.Agent{Session: s}, Out: &short}
		term.transcript()
		for _, entry := range transcriptEntries(s.Messages(), s.Operations()) {
			fmt.Fprintln(&full, entry.text)
		}
		for _, text := range []string{short.String(), full.String()} {
			for _, row := range []string{"Cancelled command: sleep 30", "Cancelled command: wrapped command", "Cancelled wait for lander, scout", "Cancelled wait\n"} {
				if strings.Count(text, row) != 1 {
					t.Fatalf("expected one %q in transcript:\n%s", row, text)
				}
			}
			if strings.Contains(text, "wrong agent") || strings.Contains(text, "unmatched command") {
				t.Fatal(text)
			}
		}
		for _, m := range s.ContextMessages() {
			if strings.Contains(m.Content, "lander") {
				t.Fatalf("presentation leaked into provider history: %q", m.Content)
			}
		}
	}
	check(dir)
	check(id)
	fork, err := session.ForkID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	check(fork.ForkID)
}
