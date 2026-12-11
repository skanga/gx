package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

type codexResumeFixture struct{}

func (codexResumeFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/responses") {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var req struct {
		Input []struct {
			Type, Phase, Arguments string
			CallID                 string `json:"call_id"`
			Sealed                 string `json:"encrypted_content"`
			Sequence               json.Number
			Content                json.RawMessage
		}
	}
	if err = json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	var ordered []string
	for _, x := range req.Input {
		if x.Type == "reasoning" {
			ordered = append(ordered, x.Sealed+" "+x.Sequence.String())
		}
		if x.Phase != "" {
			ordered = append(ordered, x.Phase)
		}
	}
	expect := os.Getenv("GX_TEST_CODEX_REPLAY")
	if expect == "native-ids" {
		var calls, results []string
		for _, item := range req.Input {
			switch item.Type {
			case "function_call":
				if item.Arguments != "[]" {
					return nil, fmt.Errorf("provider call arguments changed: %q", item.Arguments)
				}
				calls = append(calls, item.CallID)
			case "function_call_output":
				results = append(results, item.CallID)
			}
		}
		if len(calls) != 1 || calls[0] != "native:0" || len(results) != 1 || results[0] != calls[0] {
			return nil, fmt.Errorf("saved IDs: calls %q, results %q", calls, results)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"Resumed."}]}]}}` + "\n\n"))}, nil
	}
	if expect == "over-limit" {
		var wire strings.Builder
		for n := 0; n < 129; n++ {
			fmt.Fprintf(&wire, "data: "+`{"type":"response.output_item.added","output_index":%d,"item":{"type":"function_call","call_id":"id%d","name":"write_file","arguments":"{\"path\":\"unexpected.txt\",\"content\":\"x\"}"}}`+"\n\n", n, n)
			fmt.Fprintf(&wire, "data: "+`{"type":"response.function_call_arguments.done","output_index":%d,"arguments":"{\"path\":\"unexpected.txt\",\"content\":\"x\"}"}`+"\n\n", n)
		}
		wire.WriteString("data: " + `{"type":"response.completed","response":{"status":"completed"}}` + "\n\n")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(wire.String()))}, nil
	}
	const imported = "commentary,archive 9007199254740993,final_answer"
	want := map[string]string{"import": imported, "reopen": imported + ",commentary,native 9007199254740995,final_answer", "switch": "", "endpoint": ""}[expect]
	if strings.Join(ordered, ",") != want || !bytes.Contains(raw, []byte("résumé")) {
		return nil, fmt.Errorf("unexpected input order or visible reply: %q", ordered)
	}
	const response = `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"Working."}]},{"type":"reasoning","encrypted_content":"native","sequence":9007199254740995},{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"Resumed."}]}]}}`
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + response + "\n\n"))}, nil
}

func writeFXReplayJournal(t *testing.T, root, repo, id string, protocol any, name, replay string, steps ...string) {
	t.Helper()
	dir := filepath.Join(root, "sessions", "v2", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	ws, _ := json.Marshal(repo)
	quoted, _ := json.Marshal(replay)
	providerID, _ := json.Marshal(protocol)
	var journal strings.Builder
	records := []string{
		fmt.Sprintf(`"kind":"session_created","id":%q,"role":"root","host":"ask","workspace":%s`, id, ws),
		fmt.Sprintf(`"kind":"set","key":"prefs","value":{"model":%q,"provider":%s,"effort":"auto","fast_mode":false}`, name, providerID),
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"help","images":[]}`,
	}
	records = append(records, steps...)
	records = append(records, fmt.Sprintf(`"kind":"item","turn":1,"type":"assistant","data":{"text":"résumé\n\ndone","provider_replay":{"source":{"provider":%s,"model":%q},"parts_json":%s}}`, providerID, name, quoted),
		`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":1`)
	for i, body := range records {
		line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, body)
		fmt.Fprintf(&journal, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), crc32.MakeTable(crc32.Castagnoli)))
	}
	if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(journal.String()), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestResumeFXCodexReplayCLI(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "codexFx12345"
	const replay = `[{"type":"message","offset":0,"length":8,"phase":"commentary"},{"type":"reasoning","encrypted_content":"archive","sequence":9007199254740993},{"type":"message","offset":10,"length":4,"phase":"final_answer"}]`
	writeFXReplayJournal(t, root, repo, id, "codex", "fixture", replay)
	for _, tc := range []struct{ mode, model, base string }{
		{"import", "fixture", "https://chatgpt.com/backend-api/codex"},
		{"reopen", "fixture", "https://chatgpt.com/backend-api/codex"},
		{"switch", "different-model", "https://chatgpt.com/backend-api/codex"},
		{"endpoint", "fixture", "http://fixture.invalid"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--provider", "codex", "--model", tc.model, "--json", "continue"}
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "GX_API_KEY=fixture", "GX_BASE_URL="+tc.base, "GX_TEST_CODEX_REPLAY="+tc.mode)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || !bytes.Contains(out, []byte("Resumed.")) {
			t.Fatalf("%s: %s (%v)", tc.mode, out, err)
		}
	}
}

func TestCodexTurnRejectsOversizedToolBatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--provider", "codex", "--model", "fixture", "--auto", "--no-save", "--json", "hello")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir(), "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture.invalid", "GX_TEST_CODEX_REPLAY=over-limit")
	out, err := cmd.Output()
	var r askResult
	if err == nil || cmd.ProcessState.ExitCode() != 1 || json.Unmarshal(out, &r) != nil || r.Error != "OpenAICodexToolCallLimitExceeded" || len(r.Calls) != 0 || r.Recovery != nil {
		t.Fatal(err, string(out))
	}
	if _, err := os.Stat(filepath.Join(cmd.Dir, "unexpected.txt")); !os.IsNotExist(err) {
		t.Fatal("workspace edit from rejected batch", err)
	}
}

func TestCodexResumeToolHistory(t *testing.T) {
	for _, tc := range []struct {
		name, id, args, wantError string
		hosted                    bool
	}{
		{"invalid arguments", "c", "[]", "InvalidToolArguments", false},
		{"oversized source ID", strings.Repeat("a", 1025), "{}", "OpenAICodexToolCallLimitExceeded", false},
		{"provider-executed ID", "native:0", "[]", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			s, err := session.Open(root, repo, false)
			if err != nil {
				t.Fatal(err)
			}
			id := s.ID()
			for _, m := range []model.Message{{Role: "user", Content: "original"}, {Role: "assistant", Calls: []model.Call{{ID: tc.id, Name: "read_file", Arguments: tc.args, ProviderExecuted: tc.hosted}}}, {Role: "tool", ToolCallID: tc.id, Content: "old result"}, {Role: "assistant", Content: "finished"}} {
				if err := s.Append(m); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--provider", "codex", "--model", "fixture", "--json", "continue")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture.invalid", "GX_TEST_CODEX_REPLAY=native-ids")
			raw, err := cmd.Output()
			var r askResult
			if json.Unmarshal(raw, &r) != nil || r.Error != tc.wantError || len(r.Calls) != 0 || r.Recovery != nil {
				t.Fatal(err, string(raw))
			}
			if tc.wantError == "" {
				if err != nil || r.Final != "Resumed." {
					t.Fatal(err, string(raw))
				}
			} else if err == nil || cmd.ProcessState.ExitCode() != 1 {
				t.Fatal(err, string(raw))
			}
		})
	}
}

func TestCodexResumeImportedProviderExecutedCall(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "hostedFx1234"
	dir := filepath.Join(root, "sessions", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ws, _ := json.Marshal(repo)
	meta := fmt.Sprintf(`{"schema_version":4,"id":%q,"origin_workspace_root":%s,"workspace_root":%s,"created_at_ms":1,"updated_at_ms":1,"conversation_language":"en","provider":"codex","model":"fixture","effort":"auto","fast_mode":false,"title":"Imported call","subagent_child":false}`, id, ws, ws)
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(meta), 0600); err != nil {
		t.Fatal(err)
	}
	var journal strings.Builder
	for i, event := range []string{
		`{"user":{"text":"check status"}}`,
		`{"tool_call":{"call_id":"native:0","tool_name":"read_file","arguments_json":"[]","argument_integrity":2,"final_identity":"00","provenance":1}}`,
		`{"tool_result":{"call_id":"native:0","tool_name":"read_file","status":"success","artifact_ref":"result-read_file-0000000000000000-0000000000000000.txt","stored_bytes":4,"completeness":"complete","preview":"done"}}`,
		`{"turn_completed":{}}`,
	} {
		fmt.Fprintf(&journal, `{"seq":%d,"timestamp_ms":1,"event":%s}`+"\n", i+1, event)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(journal.String()), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"import", "reopen"} {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--provider", "codex", "--model", "fixture", "--json", "continue")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture.invalid", "GX_TEST_CODEX_REPLAY=native-ids")
		out, err := cmd.CombinedOutput()
		cancel()
		var result askResult
		if err != nil || json.Unmarshal(out, &result) != nil || result.Final != "Resumed." || len(result.Calls) != 0 {
			t.Fatalf("%s: %s (%v)", action, out, err)
		}
	}
}
