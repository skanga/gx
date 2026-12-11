package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

type compactTransport func(*http.Request) (*http.Response, error)

func (f compactTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEditorCompactionNotice(t *testing.T) {
	for _, tc := range []struct {
		name, model, kind string
		notices           bool
	}{
		{"negotiated", "openai/gpt-5", "notice", true},
		{"fallback", "anthropic/claude-3", "agent_message_chunk", false},
		{"other model", "google/gemini", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			ss, err := session.Open(t.TempDir(), root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			w, err := workspace.Open(root, "")
			if err != nil {
				t.Fatal(err)
			}
			var wire bytes.Buffer
			c := &provider.Client{Protocol: "chat", BaseURL: "https://fixture.invalid/v1", Model: tc.model, APIKey: "test"}
			var lastRequest string
			c.HTTP = &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				lastRequest = string(raw)
				if bytes.Contains(raw, []byte("saved thinking")) {
					t.Error("client notice reached model")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + `{"choices":[{"delta":{"content":"summary notes"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))}, nil
			})}
			s := server{out: json.NewEncoder(&wire), opts: Options{Authenticate: func(context.Context) error { return nil }}, active: &active{a: &agent.Agent{Provider: c, Session: ss, Workspace: w, Mode: "full-access"}}}
			caps := object{"session": object{"notices": false}}
			if tc.notices {
				caps["session"] = object{"notices": object{}}
			}
			params, _ := json.Marshal(object{"protocolVersion": 1, "clientCapabilities": caps})
			if _, issue := s.dispatch(context.Background(), packet{Method: "initialize", Params: params}); issue != nil {
				t.Fatal(issue)
			}
			for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "one"}, {Role: "user", Content: "second"}, {Role: "assistant", Content: "two"}} {
				if err := ss.Append(m); err != nil {
					t.Fatal(err)
				}
			}
			result, issue := editorTestPrompt(t, &s, &wire, "/compact")
			if issue != nil || result.StopReason != "end_turn" {
				t.Fatal(result, issue)
			}
			var notices int
			for _, line := range strings.Split(strings.TrimSpace(wire.String()), "\n") {
				if !strings.Contains(line, "saved thinking") {
					continue
				}
				notices++
				if tc.kind == "" || !strings.Contains(line, `"sessionUpdate":"`+tc.kind+`"`) || !strings.Contains(line, tc.model) {
					t.Fatal(line)
				}
			}
			if (tc.kind == "" && notices != 0) || (tc.kind != "" && notices != 1) {
				t.Fatal(wire.String())
			}
			// With an explicit rerun list, the same text is model input.
			wire.Reset()
			params, err = json.Marshal(object{"sessionId": ss.ID(), "prompt": []object{{"type": "text", "text": "/compact"}}, "_meta": object{"fx": object{"rerun": []string{"call-1"}}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, issue := s.dispatch(context.Background(), packet{Method: "session/prompt", ID: json.RawMessage("2"), Params: params}); issue != nil {
				t.Fatal(issue)
			}
			s.workers.Wait()
			var request struct {
				Messages []struct{ Role, Content string }
			}
			if err := json.Unmarshal([]byte(lastRequest), &request); err != nil || len(request.Messages) == 0 {
				t.Fatal("missing rerun request", err)
			}
			last := request.Messages[len(request.Messages)-1]
			prompt, _, _ := strings.Cut(last.Content, "\n\n<fx-context-update>")
			if last.Role != "user" || prompt != "/compact" || !strings.Contains(wire.String(), `"stopReason":"end_turn"`) {
				t.Fatal(lastRequest, wire.String())
			}

		})
	}
}

func TestInitializeNoticeCapability(t *testing.T) {
	for _, tc := range []struct {
		caps    string
		notices bool
	}{
		{`{"session":{"notices":{}}}`, true},
		{`{"session":{"notices":{"_meta":{}}}}`, true},
		{`{}`, false}, {`false`, false}, {`{"session":null}`, false},
		{`{"session":{}}`, false}, {`{"session":[]}`, false},
		{`{"session":{"notices":null}}`, false}, {`{"session":{"notices":false}}`, false},
		{`{"session":{"notices":true}}`, false}, {`{"session":{"notices":"yes"}}`, false},
		{`{"session":{"notices":[]}}`, false},
	} {
		t.Run(tc.caps, func(t *testing.T) {
			s := server{opts: Options{Authenticate: func(context.Context) error { return nil }}}
			params := json.RawMessage(`{"protocolVersion":1,"clientCapabilities":` + tc.caps + `}`)
			_, issue := s.dispatch(context.Background(), packet{Method: "initialize", Params: params})
			if issue != nil || s.notices != tc.notices {
				t.Fatalf("initialize error %v, notices %t", issue, s.notices)
			}
		})
	}
}
