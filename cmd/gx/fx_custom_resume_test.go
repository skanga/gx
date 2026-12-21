package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/session"
)

type customReplayFixture struct{}

func (customReplayFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "POST" {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}
	wire, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	want := os.Getenv("GX_TEST_CUSTOM_REPLAY") == "match"
	if bytes.Contains(wire, []byte("sealed-fixture")) != want || bytes.Contains(wire, []byte("_tool_call_ids")) || !bytes.Contains(wire, []byte("résumé")) || !bytes.Contains(wire, []byte("Earlier standalone reply")) {
		return nil, fmt.Errorf("wrong custom replay for %s (matching %t)", r.URL.Path, want)
	}
	var frames []string
	switch {
	case strings.HasSuffix(r.URL.Path, "/completions"):
		frames = []string{`{"choices":[{"delta":{"content":"Resumed."},"finish_reason":"stop"}]}`, "[DONE]"}
	case strings.HasSuffix(r.URL.Path, "/responses"):
		frames = []string{`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Resumed."}]}]}}`}
	case strings.HasSuffix(r.URL.Path, "/messages"):
		frames = []string{`{"type":"message_start","message":{}}`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Resumed."}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`}
	default:
		return nil, fmt.Errorf("wrong custom route %s", r.URL.Path)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
}
func TestResumeFXCustomConnectionReplayCLI(t *testing.T) {
	const base = "http://127.0.0.1:1/v1"
	for _, tc := range []struct{ protocol, digest, parts string }{
		{"openai-chat-completions", "dacb2dc8f3f17863c3b8ca14bac6447f4c9391339ce7eba9bf767462a81e9246", `{"reasoning_content":null,"reasoning_details":[{"signature":"sealed-fixture"}],"_tool_call_ids":[]}`},
		{"openai-responses", "9e418bce197007df40483c87766ba25861b5009f03851fa46868781d1ae86b44", `[{"type":"reasoning","encrypted_content":"sealed-fixture","summary":[]}]`},
		{"anthropic-messages", "431f43498fe63de9f2df015d18bd0f285e4e065349a1a8665903d2d061e4ad0a", `[{"type":"thinking","thinking":"investigate","signature":"sealed-fixture"},{"type":"redacted_thinking","data":"protected"}]`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "customFx1234"
			source := map[string]string{"name": "local", "binding": tc.digest}
			writeFXReplayJournal(t, root, repo, id, source, "fixture", tc.parts, `"kind":"item","turn":1,"type":"assistant","data":{"text":"Earlier standalone reply"}`)
			writeSettings := func(url string) {
				settings := fmt.Sprintf(`{"providers":{"local":{"protocol":%q,"base_url":%q,"auth":{"type":"none"}},"other":{"protocol":%q,"base_url":%q,"auth":{"type":"none"}}}}`, tc.protocol, url, tc.protocol, base)
				if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(settings), 0600); err != nil {
					t.Fatal(err)
				}
			}
			run := func(expect string, args ...string) ([]byte, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				flags := append([]string{"-test.run=^TestAskProcess$", "--", "ask", "--resume", id}, args...)
				if expect != "refused" {
					flags = append(flags, "--json")
				}
				cmd := exec.CommandContext(ctx, os.Args[0], append(flags, "continue")...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "GX_PROVIDER=", "GX_MODEL=", "GX_TEST_CUSTOM_REPLAY="+expect)
				return cmd.CombinedOutput()
			}
			writeSettings(base + "/changed")
			log, err := run("refused")
			if err == nil || !bytes.Contains(log, []byte("connection changed")) {
				t.Fatalf("changed endpoint: %v %s", err, log)
			}
			writeSettings(base)
			for _, turn := range []struct{ route, name, expect string }{{"local", "fixture", "match"}, {"local", "different", "mismatch"}, {"other", "fixture", "mismatch"}, {"local", "fixture", "match"}} {
				out, err := run(turn.expect, "--provider", turn.route, "--model", turn.name)
				var result askResult
				if err != nil || json.Unmarshal(out, &result) != nil || result.Final != "Resumed." {
					t.Fatalf("%+v: %v %s", turn, err, out)
				}
			}
			detail, err := session.Inspect(root, repo, id, 0)
			if err != nil || len(detail.History) != 5 || len(detail.History[0].Execution.Steps) != 1 || detail.History[0].Execution.Steps[0].Assistant == nil || *detail.History[0].Execution.Steps[0].Assistant != "Earlier standalone reply" || detail.History[0].Assistant == nil || *detail.History[0].Assistant != "résumé\n\ndone" {
				t.Fatalf("imported turn boundaries: %v %+v", err, detail.History)
			}

		})
	}
}
