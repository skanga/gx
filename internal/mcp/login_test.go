package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type callbackListener struct {
	incoming chan net.Conn
	closed   chan struct{}
	once     sync.Once
}

func (l *callbackListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.incoming:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *callbackListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 28321}
}
func (l *callbackListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }

func TestLoginThroughCallbackAndRestore(t *testing.T) {
	for _, mode := range []string{"browser", "paste", "browser-with-paste", "loopback-after-eof", "refused", "refused-refresh", "refused-retry", "registration", "response", "redemption", "unchecked"} {
		t.Run(mode, func(t *testing.T) { testLoginThroughCallbackAndRestore(t, mode) })
	}
}

func testLoginThroughCallbackAndRestore(t *testing.T, mode string) {
	storage, cwd := t.TempDir(), t.TempDir()
	const resource = "https://mcp.example/docs"
	const issuer = "https://issuer.example"
	err := os.WriteFile(filepath.Join(storage, "mcp.json"), []byte(`{"mcpServers":{"docs":{"type":"http","url":"https://mcp.example/docs"}}}`), 0600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var r Runtime
	defer r.Close()
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		t.Fatal(err)
	}
	q, err := openRevocations(ctx, storage)
	if err != nil {
		t.Fatal(err)
	}
	kept := q.keep(revocation{Saved: time.Now().UnixMilli(), Token: "previous-fixture", Hint: "access_token", Client: "previous-client", Method: "none", Endpoint: issuer + "/revoke", Server: resource})
	q.close()
	if !kept {
		t.Fatal("failed to seed prior sign-out")
	}
	refusal := strings.HasPrefix(mode, "refused")
	badStage := mode == "registration" || mode == "response" || mode == "redemption"
	var refreshes int
	var challenge string
	var requests []string
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.Path)
		status := 200
		headers := http.Header{"Content-Type": {"application/json"}}
		var response any
		switch req.URL.Path {
		case "/docs":
			if req.Header.Get("Authorization") == "Bearer private-fixture" {
				if mode == "unchecked" {
					status = 503
				}
				if refusal {
					status = 401
					headers.Set("WWW-Authenticate", `Bearer error=invalid_token, error_description="No authorization provided"`)
				}
				response = map[string]any{}
				break
			}
			if req.Header.Get("Authorization") == "Bearer renewed-fixture" {
				status = 503
				break
			}
			status = 401
			metadata := "/resource-info"
			if mode == "browser" {
				metadata = "https://mcp.example:443/resource-info"
			}
			headers.Set("WWW-Authenticate", `Bearer resource_metadata="`+metadata+`", scope="read"`)
		case "/resource-info":
			response = map[string]any{"resource": resource, "authorization_servers": []string{issuer}}
		case "/.well-known/oauth-authorization-server":
			response = map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "registration_endpoint": issuer + "/register", "code_challenge_methods_supported": []string{"S256"}, "authorization_response_iss_parameter_supported": true}
		case "/register":
			if mode == "registration" {
				status = 403
				break
			}
			var registration struct {
				Redirect []string `json:"redirect_uris"`
			}
			if err := json.NewDecoder(req.Body).Decode(&registration); err != nil || len(registration.Redirect) != 1 || registration.Redirect[0] != "http://127.0.0.1:28321/callback" {
				t.Error("bad registration")
			}
			response = map[string]string{"client_id": "registered-client"}
		case "/revoke":
			if req.FormValue("token") != "previous-fixture" || req.FormValue("client_id") != "previous-client" {
				t.Error("unexpected sign-in revocation")
			}
			status = 204
		case "/token":
			if mode == "redemption" {
				status = 400
				response = map[string]string{"error": "invalid_grant", "error_description": "hostile-private-value"}
				break
			}
			if req.FormValue("grant_type") == "refresh_token" {
				refreshes++
				if mode == "refused-refresh" {
					status = 429
				} else {
					response = map[string]string{"access_token": "renewed-fixture", "token_type": "Bearer"}
				}
				break
			}
			sum := sha256.Sum256([]byte(req.FormValue("code_verifier")))
			if challenge != base64.RawURLEncoding.EncodeToString(sum[:]) || req.FormValue("code") != "approved" || req.FormValue("client_id") != "registered-client" || req.FormValue("resource") != resource {
				t.Error("bad token exchange")
			}
			reply := map[string]any{"access_token": "private-fixture", "token_type": "Bearer", "expires_in": 3600}
			if mode != "refused" {
				reply["refresh_token"] = "private-refresh"
			}
			response = reply
		default:
			t.Errorf("unexpected request %s", req.URL)
			status = 404
		}
		data, _ := json.Marshal(response)
		return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	listener := &callbackListener{incoming: make(chan net.Conn), closed: make(chan struct{})}
	browser := func(ctx context.Context, raw string) {
		page, err := url.Parse(raw)
		if err != nil {
			t.Error(err)
			cancel()
			return
		}
		q := page.Query()
		challenge = q.Get("code_challenge")
		if page.Path != "/authorize" || challenge == "" || q.Get("code_challenge_method") != "S256" || q.Get("scope") != "read" {
			t.Error("bad authorize URL")
			cancel()
			return
		}
		for _, test := range []struct {
			state, iss string
			status     int
		}{{"wrong", issuer, 400}, {q.Get("state"), "wrong", 400}, {q.Get("state"), issuer, 200}} {
			up, down := net.Pipe()
			listener.incoming <- up
			values := url.Values{"code": {"approved"}, "state": {test.state}, "iss": {test.iss}}
			fmt.Fprintf(down, "GET /callback?%s HTTP/1.1\r\nHost: 127.0.0.1:28321\r\nConnection: close\r\n\r\n", values.Encode())
			resp, err := http.ReadResponse(bufio.NewReader(down), nil)
			if err != nil {
				t.Error(err)
				cancel()
				return
			}
			resp.Body.Close()
			down.Close()
			if resp.StatusCode != test.status {
				t.Errorf("callback returned %d", resp.StatusCode)
				cancel()
				return
			}
		}
	}
	var output bytes.Buffer
	if mode != "browser" && !refusal {
		// The prompt has finished writing before login starts reading.
		attempt := 0
		r.LoginReadLine = func(ctx context.Context) (string, error) {
			raw := strings.TrimSpace(strings.SplitN(output.String(), "\n", 3)[1])
			page, err := url.Parse(raw)
			if err != nil {
				return "", err
			}
			q := page.Query()
			challenge = q.Get("code_challenge")
			if mode == "loopback-after-eof" {
				go browser(ctx, raw)
				return "", io.EOF
			}
			values := url.Values{"code": {"approved"}, "state": {q.Get("state")}, "iss": {issuer}}
			if mode == "response" {
				values.Del("code")
				values.Set("error", "access_denied")
			}
			callback := q.Get("redirect_uri") + "?" + values.Encode()
			attempt++
			switch attempt {
			case 1:
				return strings.Replace(callback, "28321", "28322", 1), nil
			case 2:
				return callback + "#fragment", nil
			case 3:
				return callback + "&state=duplicate", nil
			case 4:
				return strings.Replace(callback, "/callback?", "/other?", 1), nil
			default:
				return callback, io.EOF
			}
		}
	}
	server := *r.server("docs")
	if mode == "browser" {
		server.oauth.CallbackPort = 28321
		err := r.loginWith(ctx, storage, cwd, server, &output, true, func(network, address string) (net.Listener, error) {
			if network != "tcp4" || address != listener.Addr().String() {
				t.Fatalf("unexpected callback address %s %s", network, address)
			}
			return nil, &net.OpError{Op: "listen", Net: network, Err: syscall.EADDRINUSE}
		}, func(context.Context, string) { t.Fatal("opened browser with occupied callback port") })
		const want = "Couldn't sign in to docs: port 28321 is in use, maybe by another app signing in. Try again once it's free."
		if err == nil || err.Error() != want || len(requests) != 0 || output.Len() != 0 {
			t.Fatalf("occupied callback port: err=%v requests=%v output=%q", err, requests, output.String())
		}
	}
	err = r.loginWith(ctx, storage, cwd, server, &output, mode == "browser" || mode == "browser-with-paste" || refusal, func(string, string) (net.Listener, error) { return listener, nil }, func(ctx context.Context, raw string) {
		if mode == "browser-with-paste" {
			return
		}
		if mode != "browser" && !refusal {
			t.Fatal("opened browser during manual login")
		}
		browser(ctx, raw)
	})
	select {
	case <-listener.closed:
	default:
		t.Fatal("login left the callback listener open")
	}
	events, _ := SignInEvents()
	last := events[len(events)-1]
	kind, reason := "signed_in", "none"
	switch {
	case refusal:
		kind, reason = "sign_in_failed", "login_refused"
	case badStage:
		kind, reason = "sign_in_failed", mode
	case mode == "unchecked":
		kind = "signed_in_unchecked"
	}
	if last.Kind != kind || last.Reason != reason || last.Server != "docs" {
		t.Fatalf("unexpected sign-in event: %+v", last)
	}
	if badStage {
		if mode == "response" {
			const want = "Couldn't sign in to docs: the sign-in page returned an error (access_denied)."
			if err == nil || err.Error() != want || slices.Contains(requests, "/token") {
				t.Fatalf("authorization refusal: %v, requests %v", err, requests)
			}
		}
		if mode == "redemption" {
			const want = "Couldn't sign in to docs: it didn't accept the sign-in (invalid_grant: hostile-private-value)."
			if err == nil || err.Error() != want {
				t.Fatalf("token refusal: %v", err)
			}
			if _, found, err := storedCredential(ctx, storage, cwd, server, nil); err != nil || found {
				t.Fatalf("failed token exchange saved a login: %v", err)
			}
		}
		if err == nil {
			t.Fatalf("accepted %s failure", mode)
		}
		return
	}
	if refusal {
		const want = `Couldn't sign in to docs: docs refused the new login (invalid_token: "No authorization provided").`
		if err == nil || err.Error() != want || strings.Contains(output.String(), "Signed in") {
			t.Fatalf("unexpected refusal: %v, output %q", err, output.String())
		}
		if (refreshes == 1) != (mode != "refused") || refreshes > 1 {
			t.Fatalf("unexpected refresh count %d", refreshes)
		}
		if _, found, err := storedCredential(ctx, storage, cwd, *r.server("docs"), nil); err != nil || found {
			t.Fatal("refused grant was saved", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 7 || requests[6] != "/revoke" || !strings.Contains(output.String(), "Signed in to docs") || strings.Contains(output.String(), "private-") {
		t.Fatal("unexpected sign-in output or requests")
	}
	rows, _, err := Inventory(storage, cwd)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	access, err := requestAccess(ctx, storage, cwd, rows[0])
	if err != nil || access.token != "private-fixture" {
		t.Fatal("new session could not restore grant", err)
	}
}

func TestLoginWithOccupiedTCPPort(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("loopback sockets unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	server := Server{Name: "docs", Transport: "http", Status: "not_started"}
	server.oauth.CallbackPort = uint16(port)
	var r Runtime
	err = r.loginWith(context.Background(), t.TempDir(), t.TempDir(), server, io.Discard, false, net.Listen, nil)
	want := fmt.Sprintf("Couldn't sign in to docs: port %d is in use, maybe by another app signing in. Try again once it's free.", port)
	if err == nil || err.Error() != want {
		t.Fatalf("occupied TCP port: %v", err)
	}
}

func TestFreshLoginRetainsCallbackInput(t *testing.T) {
	r := Runtime{LoginReadLine: func(context.Context) (string, error) { return "callback", nil }}
	defer r.Close()
	if _, err := r.Refresh(context.Background(), t.TempDir(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if r.LoginReadLine == nil {
		t.Fatal("first refresh discarded the callback input")
	}
}

func TestResourceOriginAndPath(t *testing.T) {
	for _, tc := range []struct {
		server, resource string
		want             bool
	}{
		{"https://x.com:443/a/mcp", "https://X.com/a/", true},
		{"https://x.com/mcp", "https://x.com:443", true},
		{"http://[::1]:80/mcp", "http://[::1]/", true},
		{"https://x.com/mcp", "https://x.com/mc", false},
		{"https://x.com/mcp", "https://x.com:8443/mcp", false},
		{"https://x.com/mcp", "http://x.com/mcp", false},
		{"https://x.com/mcp", "https://other.com/mcp", false},
		{"https://x.com/mcp", "https://user@x.com/mcp", false},
	} {
		u, err := url.Parse(tc.server)
		if err != nil || resourceMatches(u, tc.resource) != tc.want {
			t.Errorf("%s vs %s want %t", tc.server, tc.resource, tc.want)
		}
	}
}
