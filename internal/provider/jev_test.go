package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gx/internal/model"
)

func TestJevReviewRoutes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GX_HOME", root)
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"credential_source":"ai_gateway_api_key"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AI_GATEWAY_API_KEY", "gateway-key")
	t.Setenv("VERCEL_OIDC_TOKEN", "competing-oidc")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://127.0.0.1:4321")
	t.Setenv("TYPESAFE_BASE_URL", "http://127.0.0.1:4321/direct")
	call := model.Call{ID: "pending", Name: "read_file", Arguments: `{ "path": "go.mod" }`}
	for _, tc := range []struct{ name, key, path, modelID, auth, choice string }{
		{"direct", "direct-key", "/direct", "jev-latest", "direct-key", "caution"},
		{"gateway", "", "/v4/ai/evaluation-model", jevGatewayModel, "gateway-key", "clear"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TYPESAFE_API_KEY", tc.key)
			client := Client{Protocol: "gateway"}
			client.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != tc.path || r.Header.Get("Authorization") != "Bearer "+tc.auth {
					t.Error("wrong Jev route or credential")
				}
				if tc.key == "" && (r.Header.Get("ai-gateway-protocol-version") != "0.0.1" || r.Header.Get("ai-language-model-id") != jevGatewayModel) || tc.key != "" && r.Header.Get("ai-language-model-id") != "" {
					t.Error("wrong protocol headers")
				}
				var body struct {
					Model     string
					State     map[string]string
					Questions map[string]struct {
						Type     string
						Criteria map[string]string
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				state := body.State
				q := body.Questions["decision"]
				if body.Model != tc.modelID || q.Type != "choice" || q.Criteria["caution"] == "" || q.Criteria["clear"] == "" || state["review_policy"] != "policy" || state["review_context"] != "context" || state["pending_action_tool"] != call.Name || state["pending_action_call_id"] != call.ID || state["pending_action_arguments"] != call.Arguments {
					t.Error(body)
				}
				fmt.Fprintf(w, `{"answers":{"decision":{"choice":%q,"probabilities":{"clear":0.4}}},"providerMetadata":{"typesafe":{"confidence":{"decision":0.25}}},"usage":{"input_tokens":3,"outputTokens":4}}`, tc.choice)
			}))
			reply, err := client.ReviewJev(context.Background(), "policy", "context", call)
			want := "jev choice=" + tc.choice + " p_clear=0.400 p_caution=-1.000 confidence=0.250 input_tokens=3 output_tokens=4"
			var decision struct{ Decision, Rationale string }
			if err != nil || len(reply.Calls) != 1 || json.Unmarshal([]byte(reply.Calls[0].Arguments), &decision) != nil || decision.Decision != tc.choice || decision.Rationale != want || reply.Usage == nil || *reply.Usage.Input != 3 || *reply.Usage.Output != 4 {
				t.Fatal(reply, err)
			}
		})
	}
}

func TestJevRejectsMalformedDecision(t *testing.T) {
	for _, body := range []string{`{}`, `{"answers":{"decision":{"choice":"allow"}}}`, `{"answers":{"decision":{"choice":"clear"}}}{}`} {
		if _, err := parseJevDecision([]byte(body)); err == nil {
			t.Fatal(body)
		}
	}
}
