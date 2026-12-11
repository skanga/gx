package agent

import (
	"context"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func TestFXProfileOnResumedChildTurn(t *testing.T) {
	dir := t.TempDir()
	a := openRecoveryAgent(t, dir, false)
	store := filepath.Join(dir, "state")
	a.Profile = store
	const rootID, childID = "ProfileRoot1", "ProfileKid01"
	write := func(id, role, extra string, records ...string) {
		t.Helper()
		d := filepath.Join(store, "sessions", "v2", id)
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "lock"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		header := fmt.Sprintf(`"kind":"session_created","id":%q,"role":%q,"host":"app","workspace":%q`, id, role, dir) + extra
		var journal strings.Builder
		for i, r := range append([]string{header, `"kind":"set","key":"prefs","value":{"model":"openai/gpt-5","effort":"high","fast_mode":false}`}, records...) {
			line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, r)
			fmt.Fprintf(&journal, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), crc32.MakeTable(crc32.Castagnoli)))
		}
		if err := os.WriteFile(filepath.Join(d, "log.jsonl"), []byte(journal.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(rootID, "root", "", `"kind":"child_spawned","child":"ProfileKid01","work_id":"w","data":{"agent":"reviewer","profile":"review","started_with":{"v":1,"from":"home","permission_mode":"ask","tools":["read_file","shell"],"mcp_servers":[]}}`, `"kind":"child_finished","child":"ProfileKid01","work_id":"w","outcome":"ok"`)
	write(childID, "child", `,"parent":"ProfileRoot1"`)
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenStoredID(store, dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(filepath.Join(store, "sessions", "v2")); err != nil {
		t.Fatal(err)
	}
	parent := profile.AgentProfile{Name: "parent", Tools: profile.NameList{"*", "!shell"}}
	if err = a.Session.SetAgentProfile(parent); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store, "agents", "review")
	if err = os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "profile.json"), []byte(`{"description":"review","permission_mode":"full-access","tools":["*"],"prompt":"replace"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"first profile prompt", "updated profile prompt"} {
		if err = os.WriteFile(filepath.Join(path, "prompt.md"), []byte(prompt), 0600); err != nil {
			t.Fatal(err)
		}
		if err = a.Session.Close(); err != nil {
			t.Fatal(err)
		}
		a = openRecoveryAgent(t, dir, true)
		a.Profile = store
		seen := false
		a.ChildProvider = func(_ Provider, p profile.AgentProfile) (Provider, string) {
			if p.Model != "openai/gpt-5" || p.Effort != "high" || p.Mode != "ask" || p.Servers.Allows("other") || p.Tools.Allows("shell") {
				t.Errorf("effective profile %+v", p)
			}
			return turnFunc(func(_ context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
				seen = true
				if !slices.ContainsFunc(history, func(m model.Message) bool { return m.Role == "system" && strings.Contains(m.Content, prompt) }) {
					t.Errorf("missing prompt %q", prompt)
				}
				has := func(name string) bool {
					return slices.ContainsFunc(tools, func(t model.Tool) bool { return t.Name == name })
				}
				if !has("read_file") || has("shell") || has("write_file") {
					t.Error("wrong tool menu")
				}
				return model.Message{Role: "assistant", Content: "reviewed"}, nil
			}), "fixture"
		}
		if err = a.RunChildPrompt(context.Background(), a.Session.AgentRoster()[0], "review", nil); err != nil {
			t.Fatal(err)
		}
		if !seen {
			t.Fatal("child provider never called")
		}
	}
}
