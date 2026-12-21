//go:build unix

package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/testutil"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRefresh(t *testing.T) {
	for _, mode := range []string{"rotating", "static", "expired", "wrong team", "wrong bot", "wrong type", "absent refresh", "zero expiry"} {
		t.Run(mode, func(t *testing.T) {
			home := testutil.Workspace(t)
			if err := os.Chmod(home, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(home, "slack", "installation.json")
			if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			record, err := decode([]byte(fixture))
			if err != nil {
				t.Fatal(err)
			}
			future := time.Now().Add(time.Hour).UnixMilli()
			if mode != "expired" {
				record.RefreshExpires = &future
			}
			if mode == "static" {
				record.RefreshExpires = nil
				record.RefreshToken = nil
				record.Expires = nil
			}
			before, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, before, 0600); err != nil {
				t.Fatal(err)
			}
			var calls []string
			client := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
				route := req.URL.Path
				calls = append(calls, route)
				var body string
				switch route {
				case "/api/slack/install/config":
					if req.Method != "GET" || req.URL.Host != "fx.sh" || req.Header.Get("Authorization") != "" {
						t.Fatal("invalid config request")
					}
					body = `{"client_id":"123.456","app_id":"A1","team_id":"T1","scope":"app_mentions:read","redirect_uri":"https://fx.sh/api/slack/oauth/callback"}`
					if mode == "wrong team" {
						body = strings.Replace(body, "T1", "T2", 1)
					}
				case "/api/oauth.v2.access":
					if req.URL.Host != "slack.com" || req.Method != "POST" || req.Header.Get("Authorization") != "" || req.ParseForm() != nil || len(req.PostForm) != 3 || req.PostForm.Get("client_id") != record.ClientID || req.PostForm.Get("grant_type") != "refresh_token" || req.PostForm.Get("refresh_token") != "private-refresh" {
						t.Fatal("invalid token exchange")
					}
					body = `{"ok":true,"access_token":"next-access","refresh_token":"next-refresh","expires_in":43200}`
					switch mode {
					case "wrong type":
						body = strings.Replace(body, `"ok":true`, `"ok":true,"token_type":"user"`, 1)
					case "absent refresh":
						body = strings.Replace(body, `"refresh_token":"next-refresh",`, "", 1)
					case "zero expiry":
						body = strings.Replace(body, "43200", "0", 1)
					}
				case "/api/auth.test":
					if req.URL.Host != "slack.com" || req.Method != "POST" || req.Header.Get("Authorization") != "Bearer next-access" {
						t.Fatal("invalid identity check")
					}
					body = `{"ok":true,"team_id":"T1","user_id":"W1","bot_id":"B1"}`
					if mode == "wrong bot" {
						body = strings.Replace(body, "B1", "B2", 1)
					}
				default:
					t.Fatalf("unexpected request %s", route)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			var out bytes.Buffer
			err = refresh(context.Background(), home, &out, true, bridgeOrigin, "https://slack.com", client)
			after, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "rotating" || mode == "static" {
				var status map[string]any
				if err != nil || json.Unmarshal(out.Bytes(), &status) != nil || status["action"] != "refresh" || status["installed"] != true || strings.Contains(out.String(), "private-") || strings.Contains(out.String(), "next-") {
					t.Fatal("incorrect public result", err)
				}
			} else if err == nil || out.Len() != 0 {
				t.Fatal("invalid exchange accepted")
			}
			if mode == "rotating" {
				saved, err := decode(after)
				if err != nil || saved.AccessToken != "next-access" || *saved.RefreshToken != "next-refresh" || saved.Installer != "U2" || *saved.RefreshExpires-*saved.Expires != (30*24*time.Hour-12*time.Hour).Milliseconds() {
					t.Fatal("incorrect rotated record", err)
				}
			} else if !bytes.Equal(before, after) {
				t.Fatal("saved record changed")
			}
			want := map[string]int{"rotating": 3, "static": 1, "expired": 1, "wrong team": 1, "wrong bot": 3, "wrong type": 2, "absent refresh": 2, "zero expiry": 2}
			if len(calls) != want[mode] {
				t.Fatal(calls)
			}
		})
	}
}
