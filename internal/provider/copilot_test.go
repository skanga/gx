package provider

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"testing"

	"gx/internal/model"
)

func copilotFixture(frames ...string) *copilotRPC {
	var pipe strings.Builder
	for _, frame := range frames {
		fmt.Fprintf(&pipe, "Content-Length: %d\r\n\r\n%s", len(frame), frame)
	}
	return &copilotRPC{in: &strings.Builder{}, out: bufio.NewReader(strings.NewReader(pipe.String()))}
}

func TestCopilotProtocolAndLogin(t *testing.T) {
	for _, tc := range []struct {
		version  int
		loggedIn bool
		want     string
	}{
		{3, true, "protocol v4"}, {4, false, "gx login copilot"}, {4, true, ""},
	} {
		rpc := copilotFixture(fmt.Sprintf(`{"id":1,"result":{"ok":true,"protocolVersion":%d}}`, tc.version),
			`{"method":"account.authChanged"}`, fmt.Sprintf(`{"id":2,"result":{"isAuthenticated":%t}}`, tc.loggedIn))
		err := rpc.connect()
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}
func TestCopilotToolBoundary(t *testing.T) {
	const start = `{"method":"session.event","params":{"sessionId":"one","event":{"type":"assistant.message","data":{"toolRequests":[`
	const end = `]}}}}`
	const read = `{"name":"gx_read_file","toolCallId":"abc","arguments":{"path":"go.mod"}}`
	tools := map[string]string{"gx_read_file": "read_file"}
	for _, bad := range []string{
		start + read + `,{"name":"shell","arguments":{}}` + end,
		start + `{"name":"gx_read_file","arguments":{"path":"a","path":"b"}}` + end,
		start + `{"name":"gx_read_file","arguments":[]}` + end,
		`{"method":"session.event","params":{"sessionId":"one","event":{"type":"permission.requested"}}}`,
		`{"id":42,"method":"shellAuthentication.request"}`,
		`{"id":1,"error":{"code":-1,"message":"fixture-secret"}}`,
	} {
		got, err := copilotFixture(bad).response("one", tools, nil)
		if err == nil || strings.Contains(err.Error(), "fixture-secret") || len(got.Calls) > 0 {
			t.Fatalf("unsafe response %+v, %v", got, err)
		}
	}
	got, err := copilotFixture(start+read+end).response("one", tools, nil)
	if err != nil || len(got.Calls) != 1 || got.Calls[0].Name != "read_file" || got.Calls[0].ID != "abc" || got.Calls[0].Arguments != `{"path":"go.mod"}` {
		t.Fatal(got, err)
	}
}

func TestCopilotStream(t *testing.T) {
	rpc := copilotFixture(
		`{"method":"session.event","params":{"sessionId":"other","event":{"type":"session.idle"}}}`,
		`{"method":"session.event","params":{"sessionId":"one","event":{"type":"assistant.message_delta","data":{"deltaContent":"✓"}}}}`,
		`{"method":"session.event","params":{"sessionId":"one","event":{"type":"assistant.message","data":{"content":"✓"}}}}`,
		`{"method":"session.event","params":{"sessionId":"one","event":{"type":"assistant.usage","data":{"inputTokens":11,"outputTokens":1}}}}`,
		`{"method":"session.event","params":{"sessionId":"one","event":{"type":"session.idle"}}}`)
	var output strings.Builder
	got, err := rpc.response("one", nil, func(s string) { output.WriteString(s) })
	if err != nil || output.String() != "✓" || got.Content != "✓" || got.Usage == nil || got.Usage.Input == nil || *got.Usage.Input != 11 {
		t.Fatal(got, err)
	}
}

func TestCopilotRejectsInvalidFrame(t *testing.T) {
	for _, s := range []string{"Content-Length: 999999999\r\n\r\n", "Content-Length: 2\r\nContent-Length: 2\r\n\r\n{}", "Content-Length: 5\r\n\r\n{}"} {
		rpc := copilotRPC{out: bufio.NewReader(strings.NewReader(s))}
		if _, err := rpc.read(); err == nil {
			t.Fatal("accepted", s)
		}
	}
}
func TestCopilotCannotUseLocalLoginForHostedRequests(t *testing.T) {
	c := &Client{Protocol: "copilot", HostCredentials: true, Model: "auto"}
	if _, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hi"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "local") {
		t.Fatal(err)
	}
}
