package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/profile"
	"gx/internal/provider"
)

func TestCustomSessionConnectionAcrossClients(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	const original = `{"protocol":"openai-chat-completions","base_url":"http://localhost/v1","auth":{"type":"none"}}`
	save := func(def string) {
		providers := map[string]json.RawMessage{"other": json.RawMessage(original)}
		if def != "" {
			providers["local"] = json.RawMessage(def)
		}
		raw, err := json.Marshal(map[string]any{"providers": providers})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(storage, "settings.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want int, allowHTTP bool, input string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+storage, "GX_PROVIDER=", "GX_MODEL=fixture", "GX_TEST_FINAL_REPLY=done", "GX_TEST_TOKEN=value", "GX_TEST_ORG=org")
		if !allowHTTP {
			cmd.Env = append(cmd.Env, "GX_TEST_NO_HTTP=1")
		}
		cmd.Stdin = strings.NewReader(input)
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		_ = cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Fatalf("%v: %v, %s %s", args, cmd.ProcessState, out.String(), diag.String())
		}
		if want == 0 {
			return out.String()
		}
		return diag.String()
	}
	if err := profile.SelectProvider(storage, "other", "other", "fixture"); err != nil {
		t.Fatal(err)
	}
	save(original)
	var first struct {
		ID string `json:"session_id"`
	}
	raw := run(0, true, "", "ask", "--provider", "local", "--json", "first turn")
	if err := json.Unmarshal([]byte(raw), &first); err != nil || first.ID == "" {
		t.Fatal(raw, err)
	}
	for _, tc := range []struct {
		name, def string
		reason    error
	}{
		{"protocol", strings.Replace(original, "openai-chat-completions", "anthropic-messages", 1), provider.ErrConnectionChanged},
		{"endpoint", strings.Replace(original, "localhost", "127.0.0.1", 1), provider.ErrConnectionChanged},
		{"auth", strings.Replace(original, `"none"`, `"bearer","env":"GX_TEST_TOKEN"`, 1), provider.ErrConnectionChanged},
		{"removed", "", provider.ErrConnectionRemoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			save(tc.def)
			if diag := run(1, false, "", "ask", "--resume", first.ID, "second turn"); diag != "gx ask: "+tc.reason.Error()+"\n" {
				t.Fatal(diag)
			}
			if diag := run(1, false, "", "--resume", first.ID); diag != "gx: "+tc.reason.Error()+"\n" {
				t.Fatal(diag)
			}
			for _, method := range []string{"session/load", "session/resume"} {
				request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": method, "params": map[string]string{"sessionId": first.ID, "cwd": repo}})
				if err != nil {
					t.Fatal(err)
				}
				input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}` + "\n" + string(request) + "\n"
				replies := strings.Split(strings.TrimSpace(run(0, false, input, "acp")), "\n")
				var last struct {
					Error struct {
						Code    int
						Message string
					}
				}
				if len(replies) != 2 || json.Unmarshal([]byte(replies[1]), &last) != nil || last.Error.Code != -32600 || last.Error.Message != tc.reason.Error() {
					t.Fatal(replies)
				}
			}
		})
	}
	save(strings.TrimSuffix(original, "}") + `,"headers":{"X-Org":{"env":"GX_TEST_ORG"}},"timeouts":{"stall_ms":60000}}`)
	if output := run(0, true, "", "ask", "--resume", first.ID, "second turn"); !strings.Contains(output, "done") {
		t.Fatal(output)
	}
	save("")
	if out := run(0, true, "", "ask", "--resume", first.ID, "--provider", "other", "switch"); !strings.Contains(out, "done") {
		t.Fatal(out)
	}
	if out := run(0, true, "", "ask", "--resume", first.ID, "continue"); !strings.Contains(out, "done") {
		t.Fatal(out)
	}
}
