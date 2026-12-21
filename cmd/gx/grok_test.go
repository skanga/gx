package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
)

type grokTurnFixture struct{ turns int }

func (f *grokTurnFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != "https://cli-chat-proxy.grok.com/v1/responses" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("x-grok-user-id") != "account" || r.Header.Get("X-XAI-Token-Auth") != "xai-grok-cli" || r.Header.Get("x-authenticateresponse") != "authenticate-response" || r.Header.Get("x-grok-client-version") != "1.0.92" || r.Header.Get("x-grok-conv-id") == "" || r.Header.Get("x-grok-model-override") != "grok-fixture" {
		return nil, fmt.Errorf("unexpected Grok request to %s", r.URL)
	}
	var body struct {
		Model, Instructions string
		Stream              bool
		Store               *bool
		Input               []struct {
			Type, Role, Output string
			CallID             string `json:"call_id"`
		}
		Tools []struct{ Type, Name string }
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Model != "grok-fixture" || body.Instructions == "" || !body.Stream || body.Store == nil || *body.Store {
		return nil, errors.New("invalid Responses request")
	}
	for _, item := range body.Input {
		if item.Role == "developer" {
			return nil, errors.New("duplicate instructions")
		}
	}
	if id := os.Getenv("GX_GROK_RESUME_FIXTURE"); id != "" {
		if r.Header.Get("x-grok-conv-id") != id {
			return nil, errors.New("resume changed conversation ID")
		}
		f.turns = 1 // The resumed request must replay the previous tool output.
	}
	f.turns++
	var output string
	switch f.turns {
	case 1:
		found := false
		for _, tool := range body.Tools {
			if tool.Type == "function" && tool.Name == "read_file" {
				found = true
			}
		}
		if !found {
			return nil, errors.New("missing read_file")
		}
		output = `{"type":"function_call","id":"fc1","call_id":"one","name":"read_file","arguments":"{\"path\":\"go.mod\"}"}`
	case 2:
		found := false
		for _, item := range body.Input {
			if item.Type == "function_call_output" && item.CallID == "one" && strings.Contains(item.Output, "module gx") {
				found = true
			}
		}
		if !found {
			return nil, errors.New("missing tool result")
		}
		output = `{"type":"message","content":[{"type":"output_text","text":"The module is gx."}]}`
	default:
		return nil, errors.New("unexpected extra request")
	}
	wire := `data: {"type":"response.completed","response":{"status":"completed","output":[` + output + `]}}` + "\n\n"
	if f.turns == 1 {
		wire = `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc1","call_id":"one","name":"read_file"}}` + "\n\n" + wire
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}, nil
}

func TestGrokReadFileRoundTrip(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module gx\n"), 0600); err != nil {
		t.Fatal(err)
	}
	grant := fmt.Sprintf(`{"version":1,"access_token":"fixture-token","refresh_token":"fixture-refresh","account_id":"account","expires_at_ms":%d}`, time.Now().Add(time.Hour).UnixMilli())
	if err := gateway.WritePrivateFile(filepath.Join(home, "grok-auth.json"), []byte(grant)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"provider":"grok","grok_model":"old-model","models":{"grok":"grok-fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "-mode", "ask")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_GROK_TURN_FIXTURE=1", "GX_BASE_URL=https://custom.invalid", "GX_PROVIDER=", "GX_MODEL=")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(stdin, "Read go.mod")
	reader := bufio.NewReader(stdout)
	var transcript bytes.Buffer
	for {
		ch, err := reader.ReadByte()
		if err != nil {
			break
		}
		transcript.WriteByte(ch)
		switch {
		case bytes.HasSuffix(transcript.Bytes(), []byte("Allow? [y/N] ")):
			fmt.Fprintln(stdin, "y")
		case bytes.HasSuffix(transcript.Bytes(), []byte("gx> ")) && bytes.Contains(transcript.Bytes(), []byte("The module is gx.")):
			fmt.Fprintln(stdin, "/quit")
		}
	}
	stdin.Close()
	err = cmd.Wait()
	for _, want := range []string{"Allow?", "module gx", "The module is gx."} {
		if err != nil || !strings.Contains(transcript.String(), want) {
			t.Fatalf("missing %q: %v\n%s", want, err, transcript.String())
		}
	}
	_, saved, ok := strings.Cut(transcript.String(), "gx --resume ")
	if !ok {
		t.Fatal("missing session resume command")
	}
	id := strings.TrimSpace(saved)
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"provider":"chat","models":{"chat":"another-model"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	resumed := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--json", "What was the module name?")
	resumed.Dir = repo
	resumed.Env = append(cmd.Env, "GX_GROK_RESUME_FIXTURE="+id, "GX_PROVIDER=", "GX_MODEL=")
	raw, err := resumed.CombinedOutput()
	var result askResult
	if err != nil || json.Unmarshal(raw, &result) != nil || result.Session != id || result.Final != "The module is gx." || result.Model != "grok-fixture" || len(result.Calls) != 0 {
		t.Fatalf("resume: %v\n%s", err, raw)
	}

}

// The fx header stores a provider name, while native gx sessions include an endpoint binding.
func TestImportedGrokSessionRestoresProvider(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(home, os.DirFS("../../testdata/legacy-session")); err != nil {
		t.Fatal(err)
	}
	const id = "IerT7Kltrcr8"
	path := filepath.Join(home, "sessions", id, "session.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	cwd, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	meta["workspace_root"], meta["origin_workspace_root"] = cwd, cwd
	meta["provider"], meta["model"] = "grok", "imported-model"
	raw, err = json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"provider":"chat","models":{"chat":"wrong-model"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--json", "continue")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_PROVIDER=", "GX_MODEL=")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var result askResult
	if err == nil || json.Unmarshal(out, &result) != nil || result.Error != "MissingCredentials" || result.Model != "" || result.Session != "" || !strings.Contains(stderr.String(), "Run gx login grok") {
		t.Fatalf("resume: %v\n%s\n%s", err, out, stderr.String())
	}
}
