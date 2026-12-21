package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestChildRequestRefusals(t *testing.T) {
	const message = `{"action":"message","agent":"reviewer","message":"work",`
	for _, tc := range []struct{ args, code string }{
		{`{bad`, "invalid_json"},
		{`{"action":"wait","action":"close"}`, "invalid_json"},
		{`{"action":"wait","agent":"\udc00"}`, "invalid_json"},
		{`{"action":"wait","agent":"\ud800x"}`, "invalid_json"},
		{`[]`, "invalid_field_type"},
		{`{"request":null}`, "invalid_field_type"},
		{`{"agent":"reviewer"}`, "missing_field"},
		{`{"action":"stop"}`, "missing_field"},
		{`{"action":"fly"}`, "invalid_enum"},
		{`{"action":"message","agent":5,"message":"work"}`, "invalid_field_type"},
		{`{"action":"message","agent":"reviewer","message":null}`, "invalid_field_type"},
		{`{"request":{"action":"wait"},"message":""}`, "unknown_field"},
		{`{"action":"wait","task":""}`, "unknown_field"},
		{`{"action":"wait","agents":[]}`, "unknown_field"},
		{`{"action":"stop","agent":"reviewer","message":"actually continue"}`, "unknown_field"},
		{`{"action":"close","agent":"reviewer","report":true}`, "unknown_field"},
		{`{"action":"approve","agent":"reviewer","message":"explanation"}`, "unknown_field"},
		{`{"action":"status","agent":"Bad Name"}`, "invalid_agent"},
		{`{"action":"stop","agent":"parent"}`, "invalid_agent"},
		{`{"action":"close","agent":"a","agents":["b"]}`, "conflicting_fields"},
		{`{"action":"close","agents":[]}`, "invalid_agent"},
		{`{"action":"close","agents":["a",null]}`, "invalid_field_type"},
		{`{"action":"close","agents":["a","parent"]}`, "invalid_agent"},
		{`{"action":"message","agent":"reviewer","message":""}`, "invalid_message"},
		{message + `"instructions":"a\u0000b"}`, "invalid_instructions"},
		{message + `"report":"often"}`, "invalid_report"},
		{message + `"model":" bad"}`, "invalid_model"},
		{message + `"effort":"not an effort!"}`, "invalid_effort"},
		{message + `"profile":"Bad Profile"}`, "invalid_profile"},
		{`{"action":"message","agent":"parent","message":"done","model":" bad"}`, "invalid_parent_message"},
	} {
		_, problem := decodeChildRequest(tc.args)
		if problem == nil || problem.code != tc.code || problem.detail == "" {
			t.Errorf("%s: got %+v, want %s", tc.args, problem, tc.code)
		}
	}
}

func TestChildRequestOptionalFields(t *testing.T) {
	for _, args := range []string{
		`{"action":"wait","agent":"Any name","message":"","instructions":false}`,
		`{"action":"stop","agent":"reviewer","message":"","report":false}`,
		`{"action":"deny","agent":"reviewer","message":""}`,
		`{"action":"status","agent":"","profile":""}`,
		`{"action":"message","agent":"parent","message":"ok","instructions":"","profile":"","model":"","effort":"","report":""}`,
		`{"request":{"action":"message","agent":"reviewer","message":"\ud83d\ude03 \\uD800"}}`,
	} {
		if _, problem := decodeChildRequest(args); problem != nil {
			t.Errorf("%s: %+v", args, problem)
		}
	}
	req, problem := decodeChildRequest(`{"action":"close","agents":["beta","alpha","beta"]}`)
	if problem != nil || !slices.Equal(req.agents, []string{"beta", "alpha"}) {
		t.Fatal(req, problem)
	}
}

func TestAskChildRequestValidationBeforeClose(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	child, err := a.Session.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	id := child.ID()
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	a.ChildProvider = func(_ Provider, _ profile.AgentProfile) (Provider, string) {
		t.Error("unexpected child turn")
		return nil, ""
	}
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		last := h[len(h)-1]
		if last.Role == "user" {
			for _, tool := range tools {
				if tool.Name != "subagent" {
					continue
				}
				props := tool.Parameters["properties"].(map[string]any)
				if props["action"] == nil || props["request"] != nil {
					t.Error("subagent tool does not advertise a flat action")
				}
				return model.Message{Role: "assistant", Calls: []model.Call{toolCall("close", "subagent", map[string]string{"action": "close", "agent": "reviewer", "message": "keep this work"})}}, nil
			}
			t.Error("missing subagent tool")
		}
		var result struct {
			OK     bool
			Code   string `json:"error_code"`
			Result string
		}
		if err := json.Unmarshal([]byte(last.Content), &result); err != nil || result.OK || result.Code != "unknown_field" || !strings.Contains(result.Result, "message") {
			t.Errorf("unexpected refusal %q", last.Content)
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	if err := a.Run(context.Background(), "Check request validation."); err != nil {
		t.Fatal(err)
	}
	if got := a.Session.ChildID("reviewer"); got != id {
		t.Fatalf("invalid close changed child ID from %s to %s", id, got)
	}
}
