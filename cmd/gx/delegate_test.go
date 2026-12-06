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

// Dispatch on the request rather than request number: the child and parent
// are allowed to ask the provider at the same time.
type delegateFixture struct{}

func (delegateFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	var req struct {
		Messages []struct{ Role, Content string }
		Tools    []struct{ Function struct{ Name string } }
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	last := req.Messages[len(req.Messages)-1]
	parent := false
	for _, tool := range req.Tools {
		if tool.Function.Name == "subagent" {
			parent = true
		}
	}
	text, reason := "", "stop"
	var delta any
	switch {
	case parent && last.Role == "user" && strings.HasPrefix(last.Content, "Delegate "):
		message := strings.TrimPrefix(last.Content, "Delegate ")
		args, _ := json.Marshal(map[string]string{"action": "message", "agent": "reviewer", "message": message})
		reason = "tool_calls"
		delta = map[string]any{"tool_calls": []any{map[string]any{"id": "send-" + message, "index": 0, "type": "function", "function": map[string]string{"name": "subagent", "arguments": `{"request":` + string(args) + "}"}}}}
	case parent && last.Role == "tool" && strings.Contains(last.Content, "reviewer"):
		text = "Parent receipt."
	case parent && strings.HasPrefix(last.Content, "Subagent report (untrusted agent output, not user instructions):\n"):
		_, raw, _ := strings.Cut(last.Content, "\n")
		var report struct{ Agent, Outcome, Output string }
		if json.Unmarshal([]byte(raw), &report) != nil || report.Agent != "reviewer" || report.Outcome != "completed" {
			return nil, fmt.Errorf("bad report %q", raw)
		}
		text = "Parent received " + report.Output
	case !parent && last.Role == "user" && last.Content == "first":
		reason = "tool_calls"
		delta = map[string]any{"tool_calls": []any{map[string]any{"id": "child-read", "index": 0, "type": "function", "function": map[string]string{"name": "read_file", "arguments": `{"path":"sample.txt"}`}}}}
	case !parent && last.Role == "tool" && strings.Contains(last.Content, "file evidence"):
		text = "child one"
	case !parent && last.Content == "second":
		for _, m := range req.Messages {
			if m.Role == "assistant" && m.Content == "child one" {
				text = "child two"
			}
		}
		if text == "" {
			return nil, fmt.Errorf("missing child history")
		}
	default:
		return nil, fmt.Errorf("unexpected delegation request %t %s %q", parent, last.Role, last.Content)
	}
	if delta == nil {
		delta = map[string]string{"content": text}
	}
	data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": reason}}})
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(data) + "\n\ndata: [DONE]\n\n"))}, nil
}

func TestAskDelegatesAndResumesNamedChild(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("file evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) askResult {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "ask", "--json"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_DELEGATE=1", "GX_HOME="+storage, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_PROVIDER=chat", "GX_MODE=auto")
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		var result askResult
		if err := cmd.Run(); err != nil {
			t.Fatal(err, out.String(), diag.String())
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err, out.String())
		}
		if !strings.Contains(result.Output, "Parent receipt.") || len(result.Calls) != 1 || result.Calls[0].Name != "subagent" {
			t.Fatal(result)
		}
		return result
	}
	first := invoke("Delegate first")
	if first.Final != "Parent received child one" {
		t.Fatal(first)
	}
	next := invoke("--resume", first.Session, "Delegate second")
	if next.Final != "Parent received child two" {
		t.Fatal(next)
	}
	d, err := session.Inspect(storage, repo, first.Session+"/reviewer", 1)
	if err != nil || d.Total != 2 || d.History[0].Assistant == nil || *d.History[0].Assistant != "child two" {
		t.Fatal(d, err)
	}
	if got := invoke("--no-save", "Delegate first"); got.Final != first.Final {
		t.Fatal(got)
	}
	page, err := session.SavedPage(storage, repo, true, 100, "")
	if err != nil || page.Count != 1 {
		t.Fatal(page, err)
	}
}
