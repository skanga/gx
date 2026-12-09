//go:build unix

package sdk_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/sdk"
)

// Drive the JavaScript client against the Go ACP server over two OS pipes,
// using the same transport shape as the native addon and an in-memory provider.
func TestNodeEngineTurns(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	root, state := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("content from file"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := ""
	for run := 0; run < 2; run++ {
		requests := 0
		client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/v1/models" {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			requests++
			if run == 0 && (requests == 1 || requests == 3) {
				return response(r, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"note.txt\"}"}}]},"finish_reason":"tool_calls"}]}`), nil
			}
			if !bytes.Contains(body, []byte("content from file")) {
				t.Error("tool result missing from conversation")
			}
			return response(r, `{"choices":[{"delta":{"content":"Checked."},"finish_reason":"stop"}]}`), nil
		})}
		input, childWrite, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		childRead, output, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, node, "testdata/session.mjs", root, id)
		cmd.ExtraFiles = []*os.File{childRead, childWrite}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		childRead.Close()
		childWrite.Close()
		err = sdk.ServeACP(ctx, input, output, sdk.Options{Workspace: root, StateDir: state, Model: "fixture", APIKey: "fixture", HTTPClient: client})
		input.Close()
		output.Close()
		if childErr := cmd.Wait(); childErr != nil {
			t.Fatalf("node: %v: %s", childErr, stderr.String())
		}
		if err != nil {
			t.Fatal(err)
		}
		got := strings.TrimSpace(stdout.String())
		if got == "" || (id != "" && id != got) {
			t.Fatalf("session ID mismatch: %q", got)
		}
		id = got
	}
}
