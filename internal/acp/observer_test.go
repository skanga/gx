package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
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
		if len(events) != 6 {
			t.Fatalf("%s got %d events", tc.method, len(events))
		}
		for i, kind := range []string{"turn.start", "step.start", "model.start", "model.end", "step.end", "turn.end"} {
			e := events[i]
			if e["stepIndex"] != []float64{0, 1, 1, 1, 1, 0}[i] || e["type"] != kind || e["sessionId"] != ss.ID() || e["rootSessionId"] != ss.ID() || e["executionId"] != events[0]["turnId"] || e["turnId"] != e["executionId"] || e["contentCaptured"] != tc.capture {
				t.Fatal(e)
			}
		}
		input, exists := events[0]["data"].(object)["input"]
		if exists != tc.capture || tc.capture && (input != prompt[:65535] || events[0]["contentTruncated"] != true) || events[5]["data"].(object)["outcome"] != "completed" {
			t.Fatal("unexpected turn data", tc.method)
		}
	}
}

func TestEditorObservesDelegatedTurn(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(storage, root, false)
	if err != nil {
		t.Fatal(err)
	}
	const callID = "delegate_1"
	parent := reconnectModel(func(h []model.Message, _ []model.Tool) model.Message {
		if h[len(h)-1].Content == "retry" {
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: "retry_2", GatewayRepeatOf: callID, Name: "subagent", Arguments: `{"request":{"action":"message","agent":"reader","message":"inspect checkout"}}`}}}
		}
		if h[len(h)-1].Content == "delegate" {
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: callID, Name: "subagent", Arguments: `{"request":{"action":"message","agent":"reader","message":"inspect checkout"}}`}}}
		}
		return model.Message{Role: "assistant", Content: "done"}
	})
	child := reconnectModel(func([]model.Message, []model.Tool) model.Message {
		return model.Message{Role: "assistant", Content: "inspection complete"}
	})
	var wire bytes.Buffer
	s := server{initialized: true, out: json.NewEncoder(&wire), opts: Options{Storage: storage, Open: func(_ context.Context, cwd, id string) (*agent.Agent, error) {
		if id != "" {
			ss, err = session.OpenWorkspaceID(storage, cwd, id)
			if err != nil {
				return nil, err
			}
		}
		return &agent.Agent{Profile: storage, HookSurface: "acp", Session: ss, Workspace: w, Provider: parent, Mode: "full-access", ChildProvider: func(agent.Provider, profile.AgentProfile) (agent.Provider, string) { return child, "fixture" }}, nil
	}}}
	defer s.endSession("exit", nil)
	params, _ := json.Marshal(object{"cwd": root, "hooks": object{}})
	if _, issue := s.dispatch(context.Background(), packet{Method: "session/new", Params: params}); issue != nil {
		t.Fatal(issue)
	}
	if result, issue := editorTestPrompt(t, &s, &wire, "delegate"); issue != nil || result.StopReason != "end_turn" {
		t.Fatal(result, issue)
	}
	var childID string
	var phases []string
	for _, line := range bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n")) {
		var frame struct {
			Method string
			Params struct {
				Type, SessionID, RootSessionID, WorkID, TurnID, ParentSessionID, SourceSessionID string
				Data                                                                             object
			}
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Method != "libfx/hook" {
			continue
		}
		e := frame.Params
		if e.Type == "delegation" {
			if e.SessionID != ss.ID() || e.Data["callId"] != callID || e.Data["workId"] != callID || e.Data["operationId"] != nil {
				t.Fatal(e)
			}
			if childID == "" {
				childID = e.Data["childSessionId"].(string)
			}
			if e.Data["childSessionId"] != childID {
				t.Fatal(e)
			}
			phases = append(phases, e.Data["phase"].(string))
		} else if e.SessionID != ss.ID() {
			if e.SessionID != childID || e.ParentSessionID != ss.ID() || e.SourceSessionID != ss.ID() || e.RootSessionID != ss.ID() || e.WorkID != callID || e.TurnID != callID {
				t.Fatal(e)
			}
			if e.Type == "model.start" && (e.Data["messages"] != nil || e.Data["modelCallId"] != float64(1) || e.Data["purpose"] != "agent") {
				t.Fatal(e)
			}
			phases = append(phases, e.Type)
		}
	}
	want := "dispatched turn.start step.start model.start model.end step.end turn.end completed"
	if strings.Join(phases, " ") != want {
		t.Fatalf("got %v, want %s", phases, want)
	}

	id := ss.ID()
	for _, method := range []string{"session/close", "session/resume"} {
		raw, _ := json.Marshal(object{"sessionId": id, "cwd": root, "hooks": object{}})
		if _, issue := s.dispatch(context.Background(), packet{Method: method, Params: raw}); issue != nil {
			t.Fatal(issue)
		}
	}
	if result, issue := editorTestPrompt(t, &s, &wire, "retry"); issue != nil || result.StopReason != "end_turn" {
		t.Fatal(result, issue)
	}
	count := 0
	for _, line := range bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n")) {
		var frame struct {
			Method string
			Params struct {
				Type, SessionID string
				Data            object
			}
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Method != "libfx/hook" {
			continue
		}
		if frame.Params.SessionID == childID {
			t.Fatal("retry activated child")
		}
		if frame.Params.Type == "delegation" {
			d := frame.Params.Data
			if frame.Params.SessionID != id || d["phase"] != "replayed" || d["callId"] != "retry_2" || d["childSessionId"] != childID || d["workId"] != callID {
				t.Fatal(d)
			}
			count++
		}
	}
	if count != 1 {
		t.Fatalf("got %d replay events", count)
	}
}

func TestObserverModelCapture(t *testing.T) {
	var wire bytes.Buffer
	turn := observedTurn{server: &server{out: json.NewEncoder(&wire)}, capture: true}
	history := []model.Message{{Role: "system", Content: "instructions"}, {Role: "assistant", Content: strings.Repeat("a", observerContentLimit), Chat: &model.ChatReplay{Parts: "opaque replay"}}, {Role: "user", Content: "latest input"}}
	tools := []model.Tool{{Name: "read_file", Description: "Read a file", Parameters: map[string]any{"type": "object"}}}
	for _, capture := range []bool{true, false} {
		turn.capture = capture
		wire.Reset()
		turn.BeginModel(agent.ObservedModelRequest{Model: "fixture", Purpose: "turn", ToolChoice: "auto", History: history, Tools: tools})
		var frame struct {
			Params struct {
				ContentTruncated bool
				Data             struct{ Instructions, Messages, Tools []object }
			}
		}
		if err := json.Unmarshal(wire.Bytes(), &frame); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(wire.Bytes(), []byte("opaque replay")) {
			t.Fatal("serialized provider replay")
		}
		d := frame.Params.Data
		if !capture {
			if d.Messages != nil || d.Instructions != nil || len(d.Tools) != 1 || len(d.Tools[0]) != 1 || frame.Params.ContentTruncated {
				t.Fatal("unexpected content with capture disabled")
			}
			continue
		}
		if !frame.Params.ContentTruncated || d.Messages[1]["content"] != "latest input" || len(d.Messages[0]["content"].(string)) != observerContentLimit-len("latest input") || d.Instructions[0]["content"] != "" || d.Tools[0]["inputSchemaJson"] != nil {
			t.Fatal("incorrect capture priority or budget")
		}
	}
}

func TestDelegatedHookIdentityLimits(t *testing.T) {
	ss, err := session.Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	v := &active{a: &agent.Agent{Session: ss}}
	v.hooks.Store(&observerHooks{capture: true})
	var wire bytes.Buffer
	s := server{out: json.NewEncoder(&wire)}
	begin := s.childObserver(v)
	child, work := strings.Repeat("s", 255), strings.Repeat("é", 64)
	if begin(ss.ID(), child+"s", work, "private", false) != nil || begin(ss.ID(), child, work+"a", "private", false) != nil || wire.Len() != 0 {
		t.Fatal("oversized identity enabled child hooks")
	}
	obs := begin(ss.ID(), child, work, "accepted", false)
	if obs == nil {
		t.Fatal("boundary identity disabled hooks")
	}
	obs.End("completed")
	var frame struct {
		Params struct{ SessionID, TurnID, WorkID string }
	}
	if err := json.NewDecoder(&wire).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	if frame.Params.SessionID != child || frame.Params.TurnID != work || frame.Params.WorkID != work {
		t.Fatal(frame)
	}
}
