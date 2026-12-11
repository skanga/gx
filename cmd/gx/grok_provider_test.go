package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/gateway"
	"gx/internal/profile"
)

func TestGrokProviderCLI(t *testing.T) {
	if os.Getenv("GX_TEST_GROK_SELECTION_CHILD") == "1" {
		http.DefaultTransport = editorTransport(grokSelectionReply)
		os.Args = []string{"gx", "provider", "grok"}
		main()
		os.Exit(0)
	}
	for _, tc := range []struct{ name, credential, want, model string }{
		{"missing", "", "Signed in with Grok.\nProvider set to Grok.\n", "new-model"},
		{"expired", `{"version":1,"access_token":"old","refresh_token":"expired","account_id":"account","expires_at_ms":1}`, "Signed in with Grok.\nProvider set to Grok.\n", "new-model"},
		{"valid", `{"version":1,"access_token":"issued","refresh_token":"refresh","account_id":"account","expires_at_ms":4070908800000}`, "Grok is already selected.\n", "old-model"},
		{"damaged", "{", "", "old-model"},
		{"catalog-denied", "", "", "old-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := profile.SelectProvider(home, "grok", "grok:fixture", "old-model"); err != nil {
				t.Fatal(err)
			}
			if tc.credential != "" {
				if err := gateway.WritePrivateFile(filepath.Join(home, "grok-auth.json"), []byte(tc.credential)); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestGrokProviderCLI$")
			cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_TEST_GROK_SELECTION_CHILD=1", "GX_TEST_GROK_SCENARIO="+tc.name, "GX_NO_OPEN_BROWSER=1")
			cmd.Stdin = strings.NewReader("test-code\n")
			out, err := cmd.CombinedOutput()
			if tc.name != "valid" && tc.name != "damaged" && strings.Contains(string(out), "Grok sign-in callback listener unavailable") {
				listener, listenErr := net.Listen("tcp4", "127.0.0.1:0")
				if errors.Is(listenErr, os.ErrPermission) {
					t.Skip("builder disallows the OAuth callback listener")
				}
				if listener != nil {
					listener.Close()
				}
			}
			if tc.name == "damaged" {
				if err == nil || strings.Contains(string(out), "Open this URL") || strings.Contains(string(out), "already selected") {
					t.Fatalf("damaged login: %v, %s", err, out)
				}
			} else if tc.name == "catalog-denied" {
				if err == nil || strings.Contains(string(out), "Signed in with") || strings.Contains(string(out), "already selected") {
					t.Fatalf("catalog refusal: %v, %s", err, out)
				}
			} else if err != nil || !strings.HasSuffix(string(out), tc.want) {
				t.Fatalf("provider command: %v, %s", err, out)
			}
			if got, err := profile.Model(home, "grok:fixture"); err != nil || got != tc.model {
				t.Fatalf("model = %q, want %q, error %v", got, tc.model, err)
			}
		})
	}
}

func grokSelectionReply(r *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, ""
	switch r.URL.String() {
	case "https://auth.x.ai/oauth2/token":
		switch r.FormValue("grant_type") {
		case "refresh_token":
			status, body = 400, `{"error":"invalid_grant"}`
		case "authorization_code":
			if r.FormValue("code") != "test-code" {
				return nil, fmt.Errorf("unexpected authorization code")
			}
			body = `{"access_token":"issued","refresh_token":"refresh","expires_in":3600}`
		}
	case "https://auth.x.ai/oauth2/userinfo":
		body = `{"sub":"account"}`
	case "https://cli-chat-proxy.grok.com/v1/models":
		if r.Header.Get("Authorization") != "Bearer issued" || r.Header.Get("x-userid") != "account" {
			return nil, errors.New("wrong catalog account")
		}
		if os.Getenv("GX_TEST_GROK_SCENARIO") == "catalog-denied" {
			status = 403
		}
		body = `{"data":[{"api_backend":"responses","model":"new-model","context_window":4096,"supports_reasoning_effort":false,"reasoning_efforts":[]}]}`
	case "https://api.x.ai/v1/language-models":
		body = `{"models":[]}`
	default:
		return nil, fmt.Errorf("unexpected provider request %s", r.URL)
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}
