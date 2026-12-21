package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/provider"
)

func TestGeminiReadsWorkspaceFile(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	if err := os.WriteFile(filepath.Join(a.Workspace.Root, "fixture.txt"), []byte("from the workspace"), 0600); err != nil {
		t.Fatal(err)
	}
	requests := 0
	a.Provider = &provider.Client{Protocol: "google", Model: provider.GoogleDefaultModel, APIKey: "fixture", HTTP: &http.Client{Transport: visionTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1beta/models" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var request struct{ Model string }
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		file := "text"
		switch request.Model {
		case "gemini-3.5-flash-lite": // The agent titles the session concurrently.
		case provider.GoogleDefaultModel:
			requests++
			file = "tool"
			if requests > 1 {
				file = "text"
				for _, want := range []string{"sig-step-0", "function_result", "from the workspace"} {
					if !strings.Contains(string(body), want) {
						t.Fatalf("second request missing %q", want)
					}
				}
			}
		default:
			return nil, fmt.Errorf("unexpected model %q", request.Model)
		}
		fixture, err := os.ReadFile("../provider/testdata/google-" + file + ".sse")
		if err != nil {
			return nil, err
		}
		sse := strings.NewReplacer(`"lookup"`, `"read_file"`, `"key":"alpha"`, `"path":"fixture.txt"`).Replace(string(fixture))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})}}
	if err := a.Run(context.Background(), "Read fixture.txt"); err != nil {
		t.Fatal(err)
	}
	if requests != 2 || len(a.Session.Operations()) != 1 {
		t.Fatalf("requests=%d operations=%d", requests, len(a.Session.Operations()))
	}
}

func TestGeminiContinuesAfterTruncatedToolCall(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	requests := 0
	a.Provider = &provider.Client{Protocol: "google", Model: provider.GoogleDefaultModel, APIKey: "fixture", HTTP: &http.Client{Transport: visionTransport(func(r *http.Request) (*http.Response, error) {
		reply := func(data string) *http.Response {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}
		}
		if r.Method == http.MethodGet {
			return reply(`{}`), nil
		}
		var body struct {
			Model string
			Input json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.Model == provider.GoogleDefaultModel {
			requests++
			if requests == 1 {
				// Gemini can finish for length before emitting step.stop.
				events := []string{
					`{"event_type":"interaction.created","interaction":{}}`,
					`{"event_type":"step.start","index":0,"step":{"type":"function_call","id":"cut","name":"write_file"}}`,
					`{"event_type":"step.delta","index":0,"delta":{"type":"arguments_delta","arguments":"{\"path\":\"cut.txt\",\"content\":\"unfinished"}}`,
					`{"event_type":"interaction.completed","interaction":{"status":"incomplete"}}`,
					"[DONE]",
				}
				return reply("data: " + strings.Join(events, "\n\ndata: ") + "\n\n"), nil
			}
			if !strings.Contains(string(body.Input), "It did not run.") || strings.Contains(string(body.Input), "unfinished") {
				return nil, fmt.Errorf("incorrect recovery request: %s", body.Input)
			}
		}
		data, err := os.ReadFile("../provider/testdata/google-text.sse")
		if err != nil {
			return nil, err
		}
		return reply(string(data)), nil
	})}}
	if err := a.Run(context.Background(), "Write a short note."); err != nil {
		t.Fatal(err)
	}
	if requests != 2 || len(a.Session.Operations()) != 0 {
		t.Fatalf("requests=%d operations=%d", requests, len(a.Session.Operations()))
	}
	if _, err := os.Stat(filepath.Join(a.Workspace.Root, "cut.txt")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file state: %v", err)
	}
}
