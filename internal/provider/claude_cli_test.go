package provider

import (
	"context"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestClaudeCLIReply(t *testing.T) {
	tools := []model.Tool{{Name: "read_file"}}
	for _, raw := range []string{
		`{"is_error":true,"structured_output":{"text":"failed"}}`,
		`{"structured_output":{"tool":"shell","arguments":"{}"}}`,
		`{"structured_output":{"tool":"read_file","arguments":"[]"}}`,
		`{"structured_output":{"tool":"read_file","arguments":"{\"path\":1,\"path\":2}"}}`,
		`{"result":"not structured"}`,
		`{"structured_output":{}}`,
	} {
		if _, err := decodeClaudeReply([]byte(raw), tools); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	raw := []byte(`{"structured_output":{"tool":"read_file","arguments":"{\"path\":\"go.mod\"}","text":""}}`)
	msg, err := decodeClaudeReply(raw, tools)
	if err != nil || len(msg.Calls) != 1 || !portableToolID(msg.Calls[0].ID) || msg.Calls[0].Arguments != `{"path":"go.mod"}` {
		t.Fatalf("%+v: %v", msg, err)
	}
	final, err := decodeClaudeReply([]byte(`{"structured_output":{"text":"done","tool":"","arguments":""},"usage":{"input_tokens":7,"output_tokens":2}}`), nil)
	if err != nil || final.Content != "done" || final.Role != "assistant" || final.Usage == nil || final.Usage.Input == nil || *final.Usage.Input != 7 {
		t.Fatalf("%+v: %v", final, err)
	}
}

func TestClaudeCLIAuthBoundary(t *testing.T) {
	c := Client{Protocol: "anthropic", HostCredentials: true}
	if _, err := c.Models(context.Background()); err == nil {
		t.Fatal("accepted host credentials")
	}
	c.HostCredentials = false
	t.Setenv("ANTHROPIC_API_KEY", "fixture")
	if err := c.checkClaude(context.Background()); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatal(err)
	}
}
