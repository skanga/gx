package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/gateway"
	"gx/internal/model"
)

func TestGoogleToolRoundTrip(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	if _, err := gateway.StoreGeminiKey(func() ([]byte, error) { return []byte("fixture"), nil }); err != nil {
		t.Fatal(err)
	}
	count := 0
	c := Client{Protocol: "google", Model: "gemini-4-hydrogen", HTTP: &http.Client{Transport: googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://generativelanguage.googleapis.com/v1beta/interactions" || r.Method != "POST" || r.Header.Get("x-goog-api-key") != "fixture" || r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected Google request: %s %s", r.Method, r.URL)
		}
		var body struct {
			Model         string
			Stream, Store bool
			Input         []struct {
				Type, Signature, Name string
				Result                struct{ Content string }
			}
			Tools []struct{ Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Model != "gemini-4-hydrogen" || !body.Stream || body.Store || len(body.Tools) != 1 || body.Tools[0].Name != "lookup" {
			t.Fatalf("unexpected body: %+v", body)
		}
		file := "tool"
		count++
		if count == 2 {
			file = "text"
			if len(body.Input) != 4 || body.Input[1].Signature != "sig-step-0" || body.Input[2].Type != "function_call" || body.Input[3].Name != "lookup" || body.Input[3].Result.Content != "value of alpha is beta" {
				t.Fatalf("lost replay: %+v", body.Input)
			}
		}
		data, err := os.Open("testdata/google-" + file + ".sse")
		return &http.Response{StatusCode: 200, Body: data}, err
	})}}
	history := []model.Message{{Role: "user", Content: "look up alpha"}}
	tools := []model.Tool{{Name: "lookup", Parameters: object{"type": "object"}}}
	msg, err := c.Turn(context.Background(), history, tools, nil)
	if err != nil || len(msg.Calls) != 1 || msg.Calls[0].ID != "call_1" || msg.Calls[0].Arguments != `{"key":"alpha"}` {
		t.Fatalf("first reply: %+v %v", msg, err)
	}
	// The next turn may come after the session has been reopened.
	saved, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var resumed model.Message
	if err = json.Unmarshal(saved, &resumed); err != nil {
		t.Fatal(err)
	}
	history = append(history, resumed, model.Message{Role: "tool", ToolCallID: resumed.Calls[0].ID, Content: "value of alpha is beta"})
	var streamed strings.Builder
	msg, err = c.Turn(context.Background(), history, tools, func(s string) { streamed.WriteString(s) })
	if err != nil || msg.Content != "alpha is beta" || streamed.String() != msg.Content || msg.Usage == nil || *msg.Usage.Input != 23 {
		t.Fatalf("second reply: %+v %v", msg, err)
	}
}
func TestGoogleMissingKey(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	c := Client{Protocol: "google", Model: "gemini-4-hydrogen", HTTP: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("contacted Google without a key")
		return nil, io.EOF
	})}}
	_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "GEMINI_API_KEY") {
		t.Fatal(err)
	}
}
func TestGoogleDailyLimitStopsTurn(t *testing.T) {
	c := Client{Protocol: "google", Model: "gemini-4-hydrogen", APIKey: "fixture", HTTP: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"19104"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"too_many_requests","message":"You've reached today's AI Ultra limit for gemini-4-hydrogen in third-party apps."}}`))}, nil
	})}}
	_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hi"}}, nil, nil)
	f, ok := err.(httpFailure)
	if !ok || f.FailureKind() != "quota_exhausted" || err.Error() != "Daily limit reached for gemini-4-hydrogen; resets in 5 h 18 min. Switch models or try again after reset." {
		t.Fatal(err)
	}
}
