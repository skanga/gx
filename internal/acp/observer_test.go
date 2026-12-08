package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorNegotiatesObserverHooks(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(storage, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	var wire bytes.Buffer
	s := server{initialized: true, out: json.NewEncoder(&wire), opts: Options{Storage: storage, Open: func(context.Context, string, string) (*agent.Agent, error) {
		return &agent.Agent{Session: ss, Workspace: w, Provider: &editorSteps{}, Mode: "full-access"}, nil
	}}}
	for _, tc := range []struct {
		method           string
		hooks            object
		enabled, capture bool
	}{
		{"session/new", object{"hooks": object{}}, true, false},
		{"session/load", object{"_meta": object{"fx": object{"hooks": object{"captureContent": true}}}}, true, true},
		{"session/resume", nil, false, false},
		{"session/resume", object{"hooks": object{}}, true, false},
		{"session/load", nil, false, false},
	} {
		params := object{"cwd": root, "sessionId": ss.ID(), "mcpServers": []object{}}
		for key, value := range tc.hooks {
			params[key] = value
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		result, issue := s.dispatch(context.Background(), packet{Method: tc.method, Params: raw})
		if issue != nil {
			t.Fatal(issue)
		}
		meta := result.(object)["_meta"]
		if (meta != nil) != tc.enabled || tc.enabled && meta.(object)["fx"].(object)["hooksVersion"] != 1 {
			t.Fatal(tc.method, meta)
		}
		prompt := "inspect the checkout"
		if tc.capture {
			prompt = strings.Repeat("x", 65535) + "界"
		}
		if _, issue := editorTestPrompt(t, &s, &wire, prompt); issue != nil {
			t.Fatal(issue)
		}
		var events []object
		for _, line := range bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n")) {
			var frame object
			if err := json.Unmarshal(line, &frame); err != nil {
				t.Fatal(err)
			}
			if frame["method"] == "libfx/hook" {
				events = append(events, frame["params"].(object))
			}
		}
		if !tc.enabled {
			if len(events) != 0 {
				t.Fatal("events after disabling hooks", tc.method)
			}
			continue
		}
		if len(events) != 4 {
			t.Fatalf("%s got %d events", tc.method, len(events))
		}
		for i, kind := range []string{"turn.start", "step.start", "step.end", "turn.end"} {
			e := events[i]
			if e["stepIndex"] != []float64{0, 1, 1, 0}[i] || e["type"] != kind || e["sessionId"] != ss.ID() || e["rootSessionId"] != ss.ID() || e["executionId"] != events[0]["turnId"] || e["turnId"] != e["executionId"] || e["contentCaptured"] != tc.capture {
				t.Fatal(e)
			}
		}
		input, exists := events[0]["data"].(object)["input"]
		if exists != tc.capture || tc.capture && (input != prompt[:65535] || events[0]["contentTruncated"] != true) || events[3]["data"].(object)["outcome"] != "completed" {
			t.Fatal("unexpected turn data", tc.method)
		}
	}
}
