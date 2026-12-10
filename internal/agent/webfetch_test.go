package agent

import (
	"context"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/profile"
)

func TestWebFetchValidatesAndAuthorizesBeforeExecution(t *testing.T) {
	for _, tc := range []struct {
		name, args, rules, status, result string
		prompt                            bool
	}{
		{"invalid credential", `{"url":"https://user@example.com/docs"}`, `"deny"`, "invalid", "credential-bearing", false},
		{"deny canonical domain", `{"url":"https://EXAMPLE.com./docs"}`, `{"web_*":{"domain:EXAMPLE.*.":"deny"}}`, "denied", "policy_denied", false},
		{"wildcard allow still prompts", `{"url":"https://example.com/docs"}`, `{"web_fetch":{"domain:*":"allow"}}`, "denied", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, storage := newTestAgent(t, "auto")
			a.Profile = storage
			if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"permission":`+tc.rules+`}`), 0600); err != nil {
				t.Fatal(err)
			}
			prompted := false
			a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
				prompted = true
				if !strings.Contains(p.Text, "domain:example.com") {
					t.Error(p.Text)
				}
				return "no", nil
			}
			a.Provider = scripted(t, []model.Call{{ID: "fetch", Name: "web_fetch", Arguments: tc.args}}, nil)
			ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{DNSStart: func(info httptrace.DNSStartInfo) { t.Errorf("unexpected lookup of %s", info.Host) }})
			if err := a.Run(ctx, "fetch docs"); err != nil {
				t.Fatal(err)
			}
			ops := a.Session.Operations()
			if len(ops) != 1 || ops[0].Status != tc.status || !strings.Contains(ops[0].Result, tc.result) || prompted != tc.prompt {
				t.Fatalf("operations=%+v prompt=%v", ops, prompted)
			}
		})
	}
}

func TestFetchUsesSavedDomainAllowlist(t *testing.T) {
	a, storage := newTestAgent(t, "ask")
	a.Profile = storage
	rule, err := permissions.AllowRule("web-fetch-domain", "Example.COM.")
	if err != nil {
		t.Fatal(err)
	}
	err = profile.UpdateRules(storage, a.Workspace.Root, "workspace", func(rules []profile.Rule) []profile.Rule {
		return append(rules, rule, profile.Rule{Permission: "url", Pattern: "https://*.example.com/*", Action: "allow"})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url     string
		allowed bool
	}{
		{"https://EXAMPLE.com.:8080/path", true},
		{"https://sub.example.com/path", false},
	} {
		called := false
		a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { called = true; return "no", nil }
		ctx := context.Background()
		action, err := a.Workspace.Prepare(ctx, toolCall("fetch", "web_fetch", map[string]string{"url": tc.url}))
		if err != nil {
			t.Fatal(err)
		}
		allowed, reason, err := a.authorize(ctx, "ask", "", "", "", action, &permissions.Turn{}, true)
		if err != nil || allowed != tc.allowed || called == tc.allowed {
			t.Fatalf("%s: allowed=%v prompt=%v reason=%s err=%v", tc.url, allowed, called, reason, err)
		}
	}
}
