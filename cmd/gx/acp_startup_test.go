package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/testutil"
)

func TestEditorGatewayWarning(t *testing.T) {
	for _, tc := range []struct {
		method  string
		notices bool
	}{
		{"session/new", true}, {"session/load", true}, {"session/resume", true}, {"session/new", false},
	} {
		t.Run(tc.method, func(t *testing.T) {
			type obj = map[string]any
			repo, home := testutil.Workspace(t), t.TempDir()
			first := obj{"cwd": repo}
			if tc.method != "session/new" {
				saved, err := session.Open(home, repo, false)
				if err != nil {
					t.Fatal(err)
				}
				first["sessionId"] = saved.ID()
				if err := saved.Append(model.Message{Role: "user", Content: "saved"}); err != nil {
					t.Fatal(err)
				}
				if err := saved.Close(); err != nil {
					t.Fatal(err)
				}
			}
			var in bytes.Buffer
			enc := json.NewEncoder(&in)
			send := func(id int, method string, params obj) {
				if err := enc.Encode(obj{"jsonrpc": "2.0", "method": method, "id": id, "params": params}); err != nil {
					t.Fatal(err)
				}
			}
			caps := obj{}
			if tc.notices {
				caps["session"] = obj{"notices": obj{}}
			}
			send(1, "initialize", obj{"protocolVersion": 1, "clientCapabilities": caps})
			send(2, "session/load", obj{"cwd": repo, "sessionId": "missing"})
			send(3, tc.method, first)
			send(4, "session/new", obj{"cwd": repo})
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "acp", "--provider", "chat", "--model", "fixture")
			cmd.Dir = repo
			cmd.Stdin = &in
			cmd.Env = append(os.Environ(), "https_proxy=socks5://private:secret@proxy.test:1080", "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_API_KEY=fixture", "GX_BASE_URL=http://localhost:8196", "GX_GATEWAY_BASE_URL=https://user:private@example.com/v1?key=secret")
			output, err := cmd.CombinedOutput()
			if err != nil || bytes.Contains(output, []byte("private")) || bytes.Contains(output, []byte("key=secret")) {
				t.Fatalf("unexpected editor output, err=%v", err)
			}
			var noticeID string
			notices := 0
			var replies int
			commandsSent := false
			for _, line := range bytes.Split(bytes.TrimSpace(output), []byte("\n")) {
				var msg struct {
					ID     int
					Error  json.RawMessage
					Result struct{ SessionID string }
					Params struct {
						SessionID string
						Update    struct{ SessionUpdate, Severity, Title string }
					}
				}
				if err := json.Unmarshal(line, &msg); err != nil {
					t.Fatal(err, string(line))
				}
				if msg.ID != 0 {
					replies++
					if (msg.ID == 2) != (msg.Error != nil) {
						t.Fatal(string(line))
					}
					if msg.ID == 3 && tc.method == "session/new" {
						first["sessionId"] = msg.Result.SessionID
					}
				}
				if msg.Params.Update.SessionUpdate == "available_commands_update" {
					commandsSent = true
				}
				proxy := bytes.Contains(line, []byte("https_proxy names a socks5 proxy"))
				if !proxy && !bytes.Contains(line, []byte("GX_GATEWAY_BASE_URL=")) {
					continue
				}
				if replies != 3 || !commandsSent {
					t.Fatalf("notice out of order after %d replies, commands sent %v", replies, commandsSent)
				}
				u := msg.Params.Update
				if !tc.notices || msg.Params.SessionID == "" || u.SessionUpdate != "notice" || u.Severity != "warning" {
					t.Fatal(string(line))
				}
				if proxy {
					if notices != 0 || !strings.HasPrefix(u.Title, "https_proxy names a socks5 proxy") {
						t.Fatal(string(line))
					}
					notices++
					noticeID = msg.Params.SessionID
					continue
				}
				if notices != 1 || msg.Params.SessionID != noticeID || !strings.HasPrefix(u.Title, "GX_GATEWAY_BASE_URL=https://[redacted]@example.com/v1?[redacted] is ignored:") {
					t.Fatal(string(line))
				}
				notices++
			}
			if replies != 4 || tc.notices && (notices != 2 || noticeID != first["sessionId"]) {
				t.Fatalf("replies %d, notice session %q, first %v", replies, noticeID, first)
			}
		})
	}
}
