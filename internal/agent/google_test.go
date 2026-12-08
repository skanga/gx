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
