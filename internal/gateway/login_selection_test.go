package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gx/internal/profile"
)

func TestVercelLoginCredits(t *testing.T) {
	const offer = "Get $150 of tokens for $30 with Vercel Token Pass (https://vercel.com/get/token-pass)."
	for _, tc := range []struct {
		name, credits, want string
		mark, known, active bool
	}{
		{"balance", `{"token_pass":{"remaining":"79.92906"}}`, "Vercel Token Pass is active ($79.93 remaining).", false, true, true},
		{"invalid balance", `{"token_pass":{"remaining":"-2"}}`, "Vercel Token Pass is active.", false, true, true},
		{"explicit no pass", `{"token_pass":null}`, offer, true, true, false},
		{"timeout with catalog mark", "wait", "Vercel Token Pass is active.", true, true, true},
		{"unavailable", "unavailable", "", false, false, false},
		{"team changed", "switched", "", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("GX_HOME", root)
			t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
			t.Setenv("AI_GATEWAY_API_KEY", "other-account")
			path, err := loginPath()
			if err != nil {
				t.Fatal(err)
			}
			s := deviceSession{ID: strings.Repeat("1", 32), Issuer: "https://vercel.com", Client: "gx", Access: "login-fixture", TeamID: "team_test", Expires: time.Now().Add(time.Hour).Unix()}
			if err := writeLogin(path, s); err != nil {
				t.Fatal(err)
			}
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Authorization") != "Bearer login-fixture" || req.URL.Query().Get("teamId") != "team_test" {
					return nil, fmt.Errorf("wrong login or team")
				}
				status, body := 200, tc.credits
				switch req.URL.Path {
				case "/coding-agent/v1/models":
					body = fmt.Sprintf(`{"data":[{"id":"team/model","token_pass":%t}]}`, tc.mark)
				case "/coding-agent/v1/credits":
					switch body {
					case "wait":
						<-req.Context().Done()
						return nil, req.Context().Err()
					case "switched":
						s.TeamID = "team_new"
						if err := writeLogin(path, s); err != nil {
							return nil, err
						}
						body = `{"token_pass":null}`
					case "unavailable":
						status = 503
					}
				default:
					return nil, fmt.Errorf("unexpected path %s", req.URL.Path)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			selection, err := ActivateVercelTeam(ctx, root, "gateway:fixture")
			if tc.credits == "switched" {
				if err == nil || !strings.Contains(err.Error(), "team changed") {
					t.Fatalf("stale activation returned %v", err)
				}
				if current, err := profile.SelectedProvider(root); err != nil || current != "" {
					t.Fatalf("stale activation changed provider: %q, %v", current, err)
				}
				return
			}
			if selection.Model != "team/model" || err != nil || selection.PassNotice != tc.want || selection.PassActive != tc.active {
				t.Fatalf("selection %+v, error %v", selection, err)
			}
			active, known := profile.TokenPass(root, CurrentTeam().ID)
			if active != tc.active || known != tc.known {
				t.Fatalf("saved pass active=%t known=%t", active, known)
			}
		})
	}
}
