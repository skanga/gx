package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type gatewayTurnFixture struct{ turns int }

func (f *gatewayTurnFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "localhost:8196" || r.Header.Get("Authorization") != "Bearer own-key" {
		return nil, errors.New("incorrect gateway endpoint or credential")
	}
	if r.URL.Path == "/coding-agent/v1/models" {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture","tags":["tool-use"]}]}`))}, nil
	}
	if r.Method != "POST" || r.URL.Path != "/v4/ai/language-model" || r.Header.Get("ai-language-model-id") != "fixture" || r.Header.Get("ai-language-model-streaming") != "true" || r.Header.Get("ai-language-model-specification-version") != "4" {
		return nil, errors.New("incorrect gateway stream request")
	}
	if marker := os.Getenv("GX_TEST_HELD_REQUEST"); marker != "" {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return nil, err
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	if reply := os.Getenv("GX_TEST_FINAL_REPLY"); reply != "" {
		data, _ := json.Marshal(map[string]string{"type": "text-delta", "id": "answer", "delta": reply})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + string(data) + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"stop"}}` + "\n\n"))}, nil
	}
	var req struct {
		Prompt []struct {
			Role    string
			Content json.RawMessage
		}
		Tools []struct {
			Name        string
			InputSchema map[string]any
		}
		ToolChoice struct{ Type string }
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	hasRead := false
	for _, tool := range req.Tools {
		if tool.Name == "read_file" && tool.InputSchema["type"] == "object" {
			hasRead = true
		}
	}
	if !hasRead || req.ToolChoice.Type != "auto" || len(req.Prompt) == 0 {
		return nil, errors.New("missing prompt or tool definition")
	}
	f.turns++
	last := req.Prompt[len(req.Prompt)-1]
	var events []string
	switch f.turns {
	case 1:
		if last.Role != "user" {
			return nil, errors.New("expected opening prompt")
		}
		events = []string{`{"type":"tool-call","toolCallId":"read-1","toolName":"read_file","input":{"path":"sample.txt"}}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
	case 2:
		if last.Role != "tool" || !strings.Contains(string(last.Content), "gateway fixture contents") || !strings.Contains(string(last.Content), `"toolName":"read_file"`) || !strings.Contains(string(last.Content), `"toolCallId":"read-1"`) {

			return nil, errors.New("missing bound tool result")
		}
		events = []string{`{"type":"response-metadata","id":"g-final","modelId":"fixture"}`, `{"type":"text-delta","id":"a","delta":"File read."}`, `{"type":"finish","finishReason":{"unified":"stop"},"usage":{"inputTokens":{"total":7},"outputTokens":{"total":3}}}`}
	default:
		return nil, errors.New("unexpected extra turn")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + strings.Join(events, "\n\ndata: ") + "\n\n"))}, nil
}

func TestGatewayAskToolTurn(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("gateway fixture contents"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "-provider", "gateway", "-model", "fixture", "ask", "--json", "Read sample.txt.")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_API_KEY=unrelated", "GX_MODE=full-access")
	raw, err := cmd.Output()
	var result askResult
	if err != nil || json.Unmarshal(raw, &result) != nil || result.Final != "File read." || len(result.Calls) != 1 || result.Usage.Input == nil || *result.Usage.Input != 7 {
		t.Fatal(string(raw), err)
	}
}
