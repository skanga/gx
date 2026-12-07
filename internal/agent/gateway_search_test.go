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
	"sync/atomic"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

type searchGatewayTransport func(*http.Request) (*http.Response, error)

func (f searchGatewayTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGatewayHostedSearchTurn(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct{ name, backend, action, tool string }{
		{"default", "", "", "exa_search"},
		{"parallel", "ai_gateway_parallel_search", "allow", "parallel_search"},
		{"perplexity", "ai_gateway_perplexity_search", "allow", "perplexity_search"},
		{"ask", "", "ask", ""}, {"deny", "", "deny", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GX_WEB_SEARCH_BACKEND", tc.backend)
			a, storage := newTestAgent(t, "auto")
			a.Profile = storage
			if tc.action != "" {
				raw := fmt.Sprintf(`{"permission":{"web_search":{"*":%q}}}`, tc.action)
				if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
			}
			off := false
			if _, err := profile.SetJSONBoolSetting(storage, profile.SessionTitles, &off); err != nil {
				t.Fatal(err)
			}
			requests := 0
			a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				var body struct {
					Prompt []json.RawMessage
					Tools  []struct{ Type, ID, Name string }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				var name string
				for _, tool := range body.Tools {
					if tool.Type == "provider" && tool.ID == "gateway."+tool.Name {
						name = tool.Name
					}
					if tool.Name == "web_search" {
						t.Error("advertised local search")
					}
				}
				if name != tc.tool {
					t.Errorf("search tool %q, want %q", name, tc.tool)
				}
				prompt, _ := json.Marshal(body.Prompt)
				if n := strings.Count(string(prompt), "Use the web search tool for current public information"); (name == "" && n != 0) || (name != "" && n != 1) {
					t.Errorf("guidance count %d", n)
				}
				frames := []string{`{"type":"text-delta","delta":"Search handled."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
				if requests == 1 && name != "" {
					frames = []string{fmt.Sprintf(`{"type":"tool-call","toolCallId":"s1","toolName":%q,"input":{"query":"current release"}}`, name),
						`{"type":"tool-result","toolCallId":"s1","result":{"results":[{"url":"https://example.com/release"}]}}`,
						`{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
				} else if name != "" && !strings.Contains(string(prompt), "https://example.com/release") {
					t.Errorf("missing search result in synthesis request")
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
			})}}
			if err := a.Run(context.Background(), "Search public release information."); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.tool != "" {
				want = 2
			}
			if requests != want || len(a.Session.Operations()) != 0 {
				t.Fatalf("%d requests, operations %v", requests, a.Session.Operations())
			}
			messages := a.Session.Messages()
			if messages[len(messages)-1].Content != "Search handled." {
				t.Fatal(messages)
			}
		})
	}
}

func TestGatewayResentChildMessage(t *testing.T) {
	t.Run("resume", func(t *testing.T) { testGatewayResentChildMessage(t, false) })
	t.Run("within-turn compaction", func(t *testing.T) { testGatewayResentChildMessage(t, true) })
}

func testGatewayResentChildMessage(t *testing.T, compact bool) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	a, store := newTestAgent(t, "full-access")
	a.Profile = store
	off := false
	if _, err := profile.SetJSONBoolSetting(store, profile.SessionTitles, &off); err != nil {
		t.Fatal(err)
	}
	var childTurns atomic.Int32
	a.ChildProvider = func(profile.AgentProfile) (Provider, string) {
		return turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
			childTurns.Add(1)
			return model.Message{Role: "assistant", Content: "Child finished."}, nil
		}), "fixture"
	}
	turns := 0
	a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		turns++
		args := `{"action":"message","agent":"worker","message":"Read the notes","report":"never"}`
		frames := []string{`{"type":"text-delta","delta":"Done."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
		if turns == 1 || turns == 2 && compact || turns == 3 && !compact {
			if turns != 1 {
				if compact && strings.Contains(string(body), `"toolCallId":"delegate"`) {
					t.Error("checkpoint retained tool frames in the prompt")
				}
				args = `{"request":{"report":"never","message":"Read the notes","agent":"worker","action":"message"}}`
			}
			frames = []string{`{"type":"tool-call","toolName":"subagent","toolCallId":"delegate","input":` + args + `}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
		} else if turns == 4 && strings.Count(string(body), `"toolCallId":"delegate"`) != 4 {
			t.Errorf("resent call and results lost their original wire IDs")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
	})}}
	if compact {
		a.ToolEvent = func(c model.Call, target, status, text string, _ *session.EditSummary) {
			if c.ID == "delegate" && status == "completed" {
				err := a.Session.SaveCheckpoint(0, len(a.Session.Messages()), "Child received the task.", session.CompactionFollowUp{}, "")
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Run(ctx, "Delegate."); err != nil {
		t.Fatal(err)
	}
	if !compact {
		id := a.Session.ID()
		if err := a.Session.Close(); err != nil {
			t.Fatal(err)
		}
		var err error
		a.Session, err = session.OpenID(store, a.Workspace.Root, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Run(ctx, "Retry the call."); err != nil {
			t.Fatal(err)
		}
	}
	ops := a.Session.Operations()
	wantTurns := 4
	if compact {
		wantTurns = 3
	}
	if turns != wantTurns || childTurns.Load() != 1 || len(ops) != 2 || ops[0].Call.ID == ops[1].Call.ID || ops[1].Call.GatewayRepeatOf != "delegate" || ops[1].Status != "completed" || !compact && !strings.Contains(ops[1].Result, "work on it has ended") {
		t.Fatalf("parent requests %d, child requests %d, operations %+v", turns, childTurns.Load(), ops)
	}
}
