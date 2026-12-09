package sdk_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/sdk"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(r *http.Request, data string) *http.Response {
	return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + data + "\n\ndata: [DONE]\n\n"))}
}
func TestToolAndResume(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("content from file"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests, approvals int
	opts := sdk.Options{Workspace: root, StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture",
		Confirm: func(ctx context.Context, proposal string) (bool, error) {
			approvals++
			if !strings.Contains(proposal, "note.txt") {
				t.Fatalf("unexpected approval: %s", proposal)
			}
			return true, nil
		},
		HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/v1/models" {
				return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				t.Fatalf("unexpected request: %s", r.URL.Path)
			}
			requests++
			switch requests {
			case 1:
				return response(r, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"note.txt\"}"}}]},"finish_reason":"tool_calls"}]}`), nil
			case 2, 3:
				if !strings.Contains(string(body), "content from file") {
					t.Fatalf("missing tool result in request %d", requests)
				}
				return response(r, `{"choices":[{"delta":{"content":"Checked."},"finish_reason":"stop"}]}`), nil
			}
			return nil, errors.New("unexpected extra request")
		})}}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	out, err := e.Prompt(context.Background(), "Read note.txt.")
	if err != nil || out != "Checked." {
		t.Fatalf("%q %v", out, err)
	}
	opts.SessionID = e.ID()
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Model = ""
	resumed, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	out, err = resumed.Prompt(context.Background(), "Recall the note.")
	if err != nil || out != "Checked." || approvals != 1 || requests != 3 {
		t.Fatalf("resume: %q %v approvals=%d requests=%d", out, err, approvals, requests)
	}
}

func TestCloseCancelsActivePrompt(t *testing.T) {
	started := make(chan struct{})
	e, err := sdk.Open(sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture", HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	done := make(chan error, 1)
	go func() { _, err := e.Prompt(context.Background(), "wait"); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("ended before request: %v", err)
	}
	if _, err := e.Prompt(context.Background(), "again"); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("overlap: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := e.Prompt(context.Background(), "after close"); err == nil {
		t.Fatal("prompt accepted after close")
	}
}
