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
	"reflect"
	"strings"
	"testing"
	"time"
)

const fxGeminiSteps = `[{"type":"thought","signature":"first","summary":[{"type":"text","text":"a"},{"type":"text","text":""},{"type":"text","text":"β"}]},{"type":"thought","signature":"second"},{"type":"thought","signature":"","summary":[]}]`

type geminiResumeFixture struct{}

func (geminiResumeFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/interactions") {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}
	var body struct{ Input []map[string]any }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	var got, want []map[string]any
	var priorText bool
	for _, step := range body.Input {
		switch step["type"] {
		case "thought":
			got = append(got, step)
		case "model_output":
			raw, _ := json.Marshal(step)
			if bytes.Contains(raw, []byte("résumé")) {
				priorText = true
			}
		}
	}
	mode := os.Getenv("GX_TEST_GEMINI_REPLAY")
	if mode != "switch" {
		if err := json.Unmarshal([]byte(fxGeminiSteps), &want); err != nil {
			return nil, err
		}
		if mode == "reopen" {
			want = append(want, map[string]any{"type": "thought", "signature": "native", "summary": []any{}})
		}
	}
	if !priorText || !reflect.DeepEqual(got, want) {
		return nil, fmt.Errorf("visible history %t, Gemini steps %#v", priorText, got)
	}
	frames := []string{
		`{"event_type":"interaction.created","interaction":{"id":"i"}}`,
		`{"event_type":"step.start","index":0,"step":{"type":"thought"}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"native"}}`,
		`{"event_type":"step.stop","index":0}`,
		`{"event_type":"step.start","index":1,"step":{"type":"model_output"}}`,
		`{"event_type":"step.delta","index":1,"delta":{"type":"text","text":"Resumed."}}`,
		`{"event_type":"step.stop","index":1}`,
		`{"event_type":"interaction.completed","interaction":{"id":"i","status":"completed"}}`,
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
}

func TestResumeFXGeminiReplayCLI(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	enableGoogleExperiment(t, root)
	const id = "geminiFx1234"
	const name = "gemini-4-hydrogen"
	writeFXReplayJournal(t, root, repo, id, "google", name, fxGeminiSteps)
	for _, tc := range []struct{ mode, name string }{{"import", name}, {"switch", "gemini-4-neon"}, {"reopen", name}} {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--model", tc.name, "--json"}
		if tc.mode == "reopen" {
			if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		} else {
			args = append(args, "--provider", "google")
		}
		cmd := exec.CommandContext(ctx, os.Args[0], append(args, "continue")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_PROVIDER=", "GX_HOME="+root, "GEMINI_API_KEY=fixture", "GX_DISABLE_KEYCHAIN=1", "GX_TEST_GEMINI_REPLAY="+tc.mode)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || !bytes.Contains(out, []byte("Resumed.")) {
			t.Fatalf("%s: %v\n%s", tc.mode, err, out)
		}
	}
}
