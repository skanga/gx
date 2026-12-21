package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/testutil"
)

func TestGrokBrowserLogin(t *testing.T) {
	for _, mode := range []string{"browser", "manual-team", "identity-failed", "denied", "wrong-state"} {
		t.Run(mode, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "grok-auth.json")
			listener := testutil.NewPipeListener()
			browser := http.Client{Transport: &http.Transport{DialContext: listener.Dial}}
			defer browser.CloseIdleConnections()
			var auth *url.URL
			var calls int
			original := http.DefaultTransport
			defer func() { http.DefaultTransport = original }()
			http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				var body string
				if r.URL.Host != "auth.x.ai" || r.URL.Scheme != "https" {
					t.Error("wrong issuer")
				}
				switch r.URL.Path {
				case "/oauth2/token":
					verifier := sha256.Sum256([]byte(r.FormValue("code_verifier")))
					if r.Method != "POST" || r.FormValue("grant_type") != "authorization_code" || r.FormValue("code") != "one-code" || r.FormValue("client_id") != grokClientID || base64.RawURLEncoding.EncodeToString(verifier[:]) != auth.Query().Get("code_challenge") || r.FormValue("redirect_uri") != auth.Query().Get("redirect_uri") {
						t.Error("incorrect token exchange")
					}
					access := "issued-access"
					if mode == "manual-team" {
						access = "a." + base64.RawURLEncoding.EncodeToString([]byte(`{"principalType":"Team","principalId":"team-1"}`)) + ".b"
					}
					body = `{"access_token":"` + access + `","refresh_token":"issued-refresh","expires_in":3600}`
				case "/oauth2/userinfo":
					if mode == "manual-team" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer issued-access" {
						t.Error("incorrect userinfo request")
					}
					body = `{"sub":"person-1"}`
					if mode == "identity-failed" {
						body = "{}"
					}
				default:
					t.Error("unexpected issuer path")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var readLine func(context.Context) (string, error)
			if mode == "manual-team" {
				readLine = func(context.Context) (string, error) { return "one-code", io.EOF }
			}
			browserResult := make(chan error, 1)
			present := func(link string) {
				auth, err = url.Parse(link)
				if err != nil || auth.Host != "auth.x.ai" || auth.Path != "/oauth2/authorize" || auth.Query().Get("code_challenge_method") != "S256" || auth.Query().Get("state") == "" {
					t.Fatal("invalid authorization URL")
				}
				if readLine != nil {
					return
				}
				go func() {
					q := url.Values{"state": {auth.Query().Get("state")}, "code": {"one-code"}}
					if mode == "wrong-state" {
						q.Set("state", "different")
					}
					if mode == "denied" {
						q.Set("error", "access_denied")
					}
					resp, err := browser.Get(auth.Query().Get("redirect_uri") + "?" + q.Encode())
					if err == nil {
						resp.Body.Close()
						if (resp.StatusCode == 200) != (mode == "browser") {
							err = errors.New("incorrect browser confirmation")
						}
					}
					browserResult <- err
				}()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err = grokBrowserLogin(ctx, listener, path, present, readLine)
			if readLine == nil {
				if e := <-browserResult; e != nil {
					t.Fatal(e)
				}
			}
			if mode == "denied" || mode == "wrong-state" {
				if err == nil || calls != 0 {
					t.Fatal(err, calls)
				}
				return
			}
			if mode == "identity-failed" {
				items, e := LoadPendingTokens(filepath.Join(root, "grok-revocations.json"))
				if err == nil || e != nil || len(items) != 1 || items[0].Token != "issued-refresh" {
					t.Fatal("discarded grant was not kept", err, e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			saved, err := readGrokSession(path)
			if err != nil || saved.Refresh != "issued-refresh" || *saved.Expires < time.Now().Add(59*time.Minute).UnixMilli() {
				t.Fatal("invalid stored session", err)
			}
			if mode == "browser" && (calls != 2 || saved.Account != "person-1") || mode == "manual-team" && (calls != 1 || saved.Account != "team-1") {
				t.Fatal("incorrect account", calls)
			}
		})
	}
}
