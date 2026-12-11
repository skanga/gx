package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/provider"
)

func TestPermissionDecisionArguments(t *testing.T) {
	for _, tc := range []struct {
		args, reason string
		allow, valid bool
	}{
		{`{"decision":"clear","risk":"critical"}`, "No rationale provided.", true, true},
		{`{"decision":"caution","rationale":false}`, "No rationale provided.", false, true},
		{`{"decision":"clear","rationale":"` + strings.Repeat("x", 239) + "界" + `"}`, strings.Repeat("x", 239), true, true},
		{`{"decision":"caution","rationale":"Inspect this change."}`, "Inspect this change.", false, true},
		{`{"decision":"deny"}`, "", false, false},
		{`{"allow":true}`, "", false, false},
		{`{"decision":"caution","decision":"clear"}`, "", false, false},
		{`["clear"]`, "", false, false},
	} {
		allow, reason, failure := parseReviewDecision(model.Message{Calls: []model.Call{{Name: "permission_decision", Arguments: tc.args}}})
		valid := failure == ""
		if allow != tc.allow || reason != tc.reason || valid != tc.valid {
			t.Fatal(allow, reason, valid)
		}
	}
	if _, _, failure := parseReviewDecision(model.Message{Calls: []model.Call{{Name: "permission_decision", Arguments: `{"decision":"clear"}`, ArgumentError: "truncated"}}}); failure != "completion_argument_integrity" {
		t.Fatal("accepted damaged call")
	}
}

func TestGatewayReviewRequiresOneDecisionCall(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://127.0.0.1:4321")
	a, _ := newTestAgent(t, "auto")
	call := model.Call{ID: "pending", Name: "shell", Arguments: `{"command":"go test"}`}
	action, err := a.Workspace.Prepare(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	attempts := 0
	a.Provider = &provider.Client{Protocol: "gateway", Model: "coding", HTTP: &http.Client{Transport: searchGatewayTransport(func(req *http.Request) (*http.Response, error) {
		var body struct {
			ToolChoice      struct{ Type string }
			MaxOutputTokens int
			Tools           []struct {
				Name        string
				InputSchema map[string]any
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.ToolChoice.Type != "required" || body.MaxOutputTokens != 2048 || len(body.Tools) != 1 || body.Tools[0].Name != "permission_decision" || body.Tools[0].InputSchema["type"] != "object" {
			t.Fatal(body)
		}
		attempts++
		frame := `{"type":"text-delta","delta":"{\"allow\":true}"}`
		finish := "stop"
		if attempts == 2 {
			frame = `{"type":"tool-call","toolCallId":"verdict","toolName":"permission_decision","input":{"decision":"caution","rationale":"Check action."}}`
			finish = "tool-calls"
		}
		events := "data: " + frame + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"` + finish + `"}}` + "\n\n"
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(events)), Header: http.Header{}}, nil
	})}}
	allow, reason, err := a.review(context.Background(), action)
	if attempts != 2 || !allow || reason != "Cleared: the review named no harm with quoted evidence." || err != nil {
		t.Fatal(attempts, allow, reason, err)
	}
}

func TestGatewayConfirmsProvenCaution(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://127.0.0.1:4321")
	for _, tc := range []struct {
		second    string
		wantAllow bool
		wantSends int
	}{
		{"clear", true, 2}, {"caution", false, 2}, {"unavailable", false, 2}, {"invalid", false, 3},
	} {
		t.Run(tc.second, func(t *testing.T) {
			a, _ := newTestAgent(t, "auto")
			call := model.Call{ID: "pending", Name: "shell", Arguments: `{"command":"go test ./..."}`}
			action, err := a.Workspace.Prepare(context.Background(), call)
			if err != nil {
				t.Fatal(err)
			}
			sends := 0
			var first string
			a.Provider = &provider.Client{Protocol: "gateway", Model: "coding", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				sends++
				input := `{"decision":"caution","category":"system_harm","evidence":"go test","rationale":"first caution"}`
				if sends == 1 {
					first = string(body)
				} else {
					if first != string(body) {
						t.Fatal("confirmation did not receive the original request")
					}
					if tc.second == "unavailable" {
						return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
					}
					input = `{"decision":"` + tc.second + `","rationale":"second reply"}`
				}
				events := "data: " + `{"type":"tool-call","toolCallId":"v","toolName":"permission_decision","input":` + input + `}` + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"tool-calls"}}` + "\n\n"
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(events)), Header: http.Header{}}, nil
			})}}
			allow, reason, err := a.review(context.Background(), action)
			wantReason := "first caution"
			if tc.wantAllow {
				wantReason = "Cleared: a second review did not confirm the caution."
			}
			if allow != tc.wantAllow || reason != wantReason || sends != tc.wantSends || err != nil {
				t.Fatal(allow, reason, sends, err)
			}
		})
	}
}

func TestMalformedReviewCauses(t *testing.T) {
	for _, tc := range []struct {
		reply model.Message
		cause string
	}{
		{model.Message{Content: "yes"}, "completion_text"},
		{model.Message{Calls: []model.Call{{}, {}}}, "completion_tool_call_count"},
		{model.Message{Calls: []model.Call{{Name: "other"}}}, "completion_tool_name"},
		{model.Message{Calls: []model.Call{{Name: "permission_decision", ArgumentError: "truncated"}}}, "completion_argument_integrity"},
		{model.Message{Calls: []model.Call{{Name: "permission_decision", Arguments: "{"}}}, "arguments_json"},
		{model.Message{Calls: []model.Call{{Name: "permission_decision", Arguments: "null"}}}, "arguments_shape"},
		{model.Message{Calls: []model.Call{{Name: "permission_decision", Arguments: "{}"}}}, "arguments_decision"},
	} {
		if _, _, failure := parseReviewDecision(tc.reply); failure != tc.cause {
			t.Errorf("got %q, want %q", failure, tc.cause)
		}
	}
}
