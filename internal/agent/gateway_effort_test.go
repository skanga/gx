package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"gx/internal/provider"
	"gx/internal/session"
)

func TestGatewayEffortUpdatesSurviveCompactionAndResume(t *testing.T) {
	const name = "openai/gpt-6.1-sol"
	a, root := newTestAgent(t, "full-access")
	if _, _, err := a.Session.Rename("Effort test"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8196")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	wish := "high"
	client := &provider.Client{Protocol: "gateway", Model: name, ReasoningEffort: func() string { return wish }}
	a.Provider = client
	type request struct {
		Reasoning string
		Prompt    []struct {
			Role            string
			Content         json.RawMessage
			ProviderOptions struct {
				OpenAI struct{ ReasoningEffortUpdate string }
			}
		}
		ProviderOptions struct {
			OpenAI struct{ CompactionTrigger bool }
		}
	}
	var calls []request
	rejectUpdate := false
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	http.DefaultTransport = visionTransport(func(r *http.Request) (*http.Response, error) {
		status := 200
		body := fmt.Sprintf(`{"data":[{"id":%q,"tags":["tool-use"],"context_window":400000,"reasoning_options":[{"type":"effort","values":["low","medium","high"]}]}]}`, name)
		if r.URL.Path != "/coding-agent/v1/models" {
			var req request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			calls = append(calls, req)
			frame := `{"type":"text-delta","delta":"done"}`
			if req.ProviderOptions.OpenAI.CompactionTrigger {
				frame = `{"type":"custom","kind":"openai.compaction","providerMetadata":{"openai":{"itemId":"cmp-effort"}}}`
			}
			body = "data: " + frame + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"stop"}}` + "\n\n"
			if rejectUpdate {
				rejectUpdate = false
				status = 400
				body = `{"error":{"type":"AI_UnsupportedFunctionalityError","param":{"functionality":"Message-level reasoningEffortUpdate"}}}`
			}
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	run := func(turn int) {
		t.Helper()
		if err := a.Run(context.Background(), fmt.Sprintf("turn-%d", turn)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(r request, reasoning string, want ...string) {
		t.Helper()
		var got []string
		for i, m := range r.Prompt {
			if update := m.ProviderOptions.OpenAI.ReasoningEffortUpdate; update != "" {
				if m.Role != "system" || string(m.Content) != `""` || i+1 >= len(r.Prompt) || r.Prompt[i+1].Role != "user" {
					t.Fatal("misplaced effort update")
				}
				var parts []struct{ Text string }
				if err := json.Unmarshal(r.Prompt[i+1].Content, &parts); err != nil || len(parts) != 1 {
					t.Fatal("missing updated user prompt", err)
				}
				prompt, _, _ := strings.Cut(parts[0].Text, "\n\n<fx-context-update>")
				got = append(got, update+" "+prompt)
			}
		}
		if r.Reasoning != reasoning || strings.Join(got, ";") != strings.Join(want, ";") {
			t.Fatalf("reasoning=%q updates=%q, want %q %q", r.Reasoning, got, reasoning, want)
		}
	}
	run(1)
	check(calls[0], "high")
	wish = "low"
	rejectUpdate = true
	run(2)
	if len(calls) != 3 {
		t.Fatal(len(calls))
	}
	check(calls[1], "high", "low turn-2")
	check(calls[2], "low")
	for i := 3; i <= 6; i++ {
		run(i)
		check(calls[len(calls)-1], "high", "low turn-2")
	}
	a.Session.SwapRequestedCompaction(name)
	rejectUpdate = true
	run(7)
	n := len(calls)
	if n != 10 || !calls[n-3].ProviderOptions.OpenAI.CompactionTrigger || !calls[n-2].ProviderOptions.OpenAI.CompactionTrigger {
		t.Fatalf("checkpoint requests, total=%d", n)
	}
	check(calls[n-3], "high", "low turn-2")
	check(calls[n-2], "high")
	check(calls[n-1], "high", "low turn-7")
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(root, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	wish = "auto"
	run(8)
	last := calls[len(calls)-1]
	check(last, "high", "low turn-7", "medium turn-8")
	raw, _ := json.Marshal(last.Prompt)
	if !strings.Contains(string(raw), "cmp-effort") {
		t.Fatal("resumed request lost checkpoint")
	}

	data, err := os.ReadFile("../session/testdata/engine-v4-toolbox-effort.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	a.Session = session.NewEphemeral(a.Workspace.Root)
	if err := a.Session.RestoreEngineCheckpoint(data); err != nil {
		t.Fatal(err)
	}
	wish = "medium"
	run(9)
	last = calls[len(calls)-1]
	check(last, "high", "medium second")
	found := false
	for _, msg := range last.Prompt {
		if msg.Role == "system" && strings.Contains(string(msg.Content), "saved menu") {
			found = true
		}
	}
	if !found {
		t.Fatal("provider request lost the restored toolbox menu")
	}
}
