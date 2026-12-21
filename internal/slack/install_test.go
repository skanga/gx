//go:build unix

package slack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/testutil"
)

func TestInstall(t *testing.T) {
	for _, mode := range []string{"rotating", "static", "denied", "duplicate", "wrong identity", "extra scope", "missing installer", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			home := filepath.Join(testutil.Workspace(t), "profile")
			var listener net.Listener
			transportBrowser := &http.Transport{}
			tcp, listenErr := net.Listen("tcp4", "127.0.0.1:0")
			if listenErr == nil {
				listener = tcp
			} else {
				pipe := testutil.NewPipeListener()
				transportBrowser.DialContext = pipe.Dial
				listener = pipe
			}
			defer listener.Close()
			defer transportBrowser.CloseIdleConnections()
			browser := &http.Client{Transport: transportBrowser, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var out, notes bytes.Buffer
			challenges := make(chan string, 1)
			var calls []string
			api := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.URL.Path)
				var body string
				switch req.URL.Path {
				case "/api/slack/install/config":
					body = `{"app_id":"A1","client_id":"123.456","team_id":"T1","scope":"app_mentions:read","redirect_uri":"https://fx.sh/api/slack/oauth/callback"}`
				case "/api/oauth.v2.access":
					if err := req.ParseForm(); err != nil {
						return nil, err
					}
					sum := sha256.Sum256([]byte(req.Form.Get("code_verifier")))
					if base64.RawURLEncoding.EncodeToString(sum[:]) != <-challenges || req.Form.Get("code") != "fixture-code" || req.Form.Get("redirect_uri") != bridgeOrigin+"/api/slack/oauth/callback" || len(req.Form) != 4 {
						return nil, errors.New("incorrect exchange form")
					}
					body = `{"ok":true,"app_id":"A1","team":{"id":"T1"},"scope":"app_mentions:read","token_type":"bot","access_token":"test-access","bot_user_id":"W1","authed_user":{"id":"U2","access_token":"unwanted"}`
					if mode == "rotating" {
						body += `,"refresh_token":"test-refresh","expires_in":43200`
					}
					body += "}"
					if mode == "extra scope" {
						body = strings.Replace(body, "app_mentions:read", "app_mentions:read,chat:write", 1)
					}
					if mode == "missing installer" {
						body = strings.Replace(body, "U2", "", 1)
					}
				case "/api/auth.test":
					if req.Header.Get("Authorization") != "Bearer test-access" {
						return nil, errors.New("wrong authorization")
					}
					body = `{"ok":true,"team_id":"T1","user_id":"W1","bot_id":"B1"}`
					if mode == "wrong identity" {
						body = strings.Replace(body, "W1", "W2", 1)
					}
				default:
					return nil, errors.New("unexpected request")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			opened := make(chan string, 1)
			complete := make(chan error, 1)
			go func() {
				complete <- install(ctx, home, &out, &notes, true, func(_ context.Context, address string) bool { opened <- address; return true }, bridgeOrigin, "https://slack.com", api, func(string, string) (net.Listener, error) { return listener, nil })
			}()
			var addr string
			select {
			case addr = <-opened:
			case err := <-complete:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			u, err := url.Parse(addr)
			if err != nil {
				t.Fatal(err)
			}
			challenges <- u.Query().Get("challenge")
			state := u.Query().Get("state")
			post := func(origin, body string) *http.Response {
				req, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:"+u.Query().Get("port")+"/slack/oauth/callback", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Origin", origin)
				res, err := browser.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				return res
			}
			if post(bridgeOrigin, "state=other&code=fixture-code").StatusCode != 404 || post("https://example.invalid", "state="+state+"&code=fixture-code").StatusCode != 404 {
				t.Fatal("unrelated callback consumed")
			}
			body := "state=" + state + "&code=fixture-code"
			switch mode {
			case "denied":
				body = "state=" + state + "&error=access_denied"
			case "duplicate":
				body += "&state=" + state
			}
			success := mode == "static" || mode == "rotating"
			if mode == "cancel" {
				cancel()
			} else {
				res := post(bridgeOrigin, body)
				want := "failed"
				if success {
					want = "success"
				}
				if mode == "duplicate" {
					if res.StatusCode != 400 {
						t.Fatal(res.StatusCode)
					}
				} else if res.StatusCode != 303 || res.Header.Get("Location") != bridgeOrigin+"/api/slack/install/complete?result="+want || res.Header.Get("Cache-Control") != "no-store" {
					t.Fatal(res.StatusCode, res.Header)
				}
			}
			err = <-complete
			if (err == nil) != success {
				t.Fatal(err)
			}
			saved, err := os.ReadFile(filepath.Join(home, "slack", "installation.json"))
			if success {
				r, decodeErr := decode(saved)
				if err != nil || decodeErr != nil || r.BotID != "B1" || r.Installer != "U2" || (r.RefreshToken != nil) != (mode == "rotating") || strings.Contains(string(saved), "unwanted") || !strings.Contains(out.String(), `"action":"install"`) || strings.Contains(out.String(), "test-access") {
					t.Fatal("incorrect saved installation", err, decodeErr)
				}
			} else if !errors.Is(err, os.ErrNotExist) || out.Len() != 0 {
				t.Fatal("failed transaction persisted")
			}
			wantCalls := 1
			switch mode {
			case "rotating", "static", "wrong identity":
				wantCalls = 3
			case "extra scope", "missing installer":
				wantCalls = 2
			}
			if len(calls) != wantCalls {
				t.Fatal(calls)
			}
		})
	}
}
