package provider

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/gateway"
	"gx/internal/testutil"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func syntheticToken(sequence int32) string {
	claims := fmt.Sprintf(`{"sequence":%d,"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account"}}`, sequence)
	return "fixture." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".fixture"
}

// Exercises the pinned checkout's PKCE, 401 rotation, expiration and revocation
// without opening a browser, listening on a host socket, or using an account.
func TestSubscriptionLifecycle(t *testing.T) {
	var requests, exchanges, revocations atomic.Int32
	challenge := make(chan string, 1)
	client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			n := exchanges.Add(1)
			if n == 1 {
				r.ParseForm()
				h := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
				if base64.RawURLEncoding.EncodeToString(h[:]) != <-challenge || r.Form.Get("code") != "accepted" || r.Form.Get("client_id") != clientID {
					t.Error("incorrect authorization code exchange")
				}
			} else {
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["grant_type"] != "refresh_token" || body["refresh_token"] != fmt.Sprint("refresh", n-1) {
					t.Error("incorrect rotation request")
				}
			}
			json.NewEncoder(w).Encode(object{"access_token": syntheticToken(n), "expires_in": 3600, "refresh_token": fmt.Sprint("refresh", n)})
		case "/responses":
			n := requests.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+syntheticToken(n) || r.Header.Get("ChatGPT-Account-ID") != "fixture-account" {
				t.Error("incorrect request credentials")
			}
			if n == 1 {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, events(`{"type":"response.output_text.delta","delta":"ok"}`, responseEnd))
		case "/oauth/revoke":
			if (r.FormValue("token") != "refresh3" && r.FormValue("token") != "previous-refresh") || r.FormValue("token_type_hint") != "refresh_token" {
				t.Error("incorrect revocation")
			}
			revocations.Add(1)
		default:
			t.Errorf("unexpected route %v", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	callback := testutil.NewPipeListener()
	browser := pipeClient(t, callback)
	c := Client{Protocol: "codex", Model: "fixture", issuer: "http://issuer", BaseURL: "http://server", HTTP: client, AuthPath: filepath.Join(t.TempDir(), "gx", "auth.json"), listen: func(string, string) (net.Listener, error) { return callback, nil }}
	queue := filepath.Join(filepath.Dir(c.AuthPath), "chatgpt-revocations.json")
	for _, token := range []string{"previous-refresh", "refresh1"} {
		if _, err := gateway.KeepPendingToken(queue, token); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := c.Login(ctx, func(raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Path != "/oauth/authorize" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
			t.Fatal("incorrect authorization URL")
		}
		challenge <- q.Get("code_challenge")
		for _, state := range []string{"wrong", q.Get("state")} {
			result, err := browser.Get(q.Get("redirect_uri") + "?" + url.Values{"state": {state}, "code": {"accepted"}}.Encode())
			if err != nil {
				t.Fatal(err)
			}
			result.Body.Close()
			if state == "wrong" && result.StatusCode != 400 || state != "wrong" && result.StatusCode != 200 {
				t.Fatalf("callback returned %v", result.StatusCode)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(c.AuthPath)
	if err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatal("credential privacy", err)
	}
	turn := func() {
		t.Helper()
		msg, err := c.Turn(ctx, nil, nil, nil)
		if err != nil || msg.Content != "ok" {
			t.Fatalf("turn failed %#v %v", msg, err)
		}
	}
	turn()
	cred, err := c.load()
	if err != nil {
		t.Fatal(err)
	}
	cred.ExpiresAt = time.Now().Add(-time.Minute)
	if err = c.save(cred); err != nil {
		t.Fatal(err)
	}
	turn()
	if _, err = c.Logout(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(c.AuthPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("credentials remain")
	}
	if exchanges.Load() != 3 || requests.Load() != 3 || revocations.Load() != 2 {
		t.Fatal("unexpected endpoint call count")
	}
}

func TestCodexWaitAfterRefreshedLoginRejected(t *testing.T) {
	var refreshes, requests atomic.Int32
	client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			refreshes.Add(1)
			json.NewEncoder(w).Encode(object{"access_token": syntheticToken(2), "expires_in": 3600})
		case "/responses":
			n := requests.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+syntheticToken(n) {
				t.Error("unexpected token")
			}
			if n <= 2 {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, events(`{"type":"response.output_text.delta","delta":"resumed"}`, responseEnd))
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	c := Client{Protocol: "codex", Model: "fixture", issuer: "http://issuer", BaseURL: "http://server", HTTP: client, AuthPath: filepath.Join(t.TempDir(), "auth.json")}
	cred := credentials{AccessToken: syntheticToken(1), RefreshToken: "r1", AccountID: "fixture-account", ExpiresAt: time.Now().Add(time.Hour)}
	if err := c.save(cred); err != nil {
		t.Fatal(err)
	}
	_, err := c.Turn(context.Background(), nil, nil, nil)
	var wait *SignInExpired
	if !errors.As(err, &wait) || wait.Provider != "codex" || wait.Fingerprint == "" || c.StoredSubscriptionLoginChanged(wait.Fingerprint, wait.Account) {
		t.Fatalf("expected wait on refreshed credentials: %v", err)
	}
	cred.AccessToken = syntheticToken(3)
	if err := c.save(cred); err != nil {
		t.Fatal(err)
	}
	if !c.StoredSubscriptionLoginChanged(wait.Fingerprint, wait.Account) {
		t.Fatal("replacement login did not wake request")
	}
	reply, err := c.Turn(context.Background(), nil, nil, nil)
	if err != nil || reply.Content != "resumed" || refreshes.Load() != 1 || requests.Load() != 3 {
		t.Fatalf("resume failed: %v, refreshes %d, requests %d", err, refreshes.Load(), requests.Load())
	}
}

func TestCancelLogin(t *testing.T) {
	l := testutil.NewPipeListener()
	c := Client{AuthPath: filepath.Join(t.TempDir(), "auth.json"), issuer: "http://issuer", listen: func(string, string) (net.Listener, error) { return l, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := c.Login(ctx, func(string) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(c.AuthPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled sign-in saved credentials")
	}
}

func TestRefreshFailure(t *testing.T) {
	for _, status := range []int{400, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/oauth/token" {
					t.Error("sent turn after failed refresh")
				}
				w.WriteHeader(status)
				io.WriteString(w, `{"error":"invalid_grant","detail":"secret-detail"}`)
			}))
			c := Client{Protocol: "codex", Model: "fixture", issuer: "http://issuer", BaseURL: "http://server", AuthPath: filepath.Join(t.TempDir(), "auth.json"), HTTP: client}
			if err := c.save(credentials{AccessToken: "expired", RefreshToken: "secret-refresh", AccountID: "account"}); err != nil {
				t.Fatal(err)
			}
			_, err := c.Turn(context.Background(), nil, nil, nil)
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected error %v", err)
			}
			var expired *SignInExpired
			if errors.As(err, &expired) != (status == 400) || (expired != nil && expired.Account != "account") {
				t.Fatalf("unexpected recovery for HTTP %d: %v", status, err)
			}
			_, err = os.Stat(c.AuthPath)
			if (status == 400) != errors.Is(err, os.ErrNotExist) {
				t.Fatal("only terminal refresh rejection should remove credentials")
			}
		})
	}
}

// Two gx sessions can share one subscription. A concurrent 401 must reuse
// the first caller's rotated token so that the refresh token is spent once.
func TestConcurrentRejectedToken(t *testing.T) {
	var exchanges atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if exchanges.Add(1) == 1 {
			close(started)
		}
		<-release
		json.NewEncoder(w).Encode(object{"access_token": syntheticToken(2), "refresh_token": "r2", "expires_in": 3600})
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := Client{AuthPath: filepath.Join(t.TempDir(), "auth.json"), issuer: "http://issuer", HTTP: client}
	old := syntheticToken(1)
	if err := c.save(credentials{AccessToken: old, RefreshToken: "r1", AccountID: "fixture-account", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	refresh := func() {
		cred, err := c.access(ctx, old)
		if err == nil && cred.AccessToken != syntheticToken(2) {
			err = errors.New("wrong rotated token")
		}
		results <- err
	}
	go refresh()
	select {
	case <-started:
	case <-ctx.Done():
		close(release)
		t.Fatal("refresh never started")
	}
	go refresh()
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if exchanges.Load() != 1 {
		t.Errorf("rotated %d times", exchanges.Load())
	}
}

func TestCodexSessionFileLinks(t *testing.T) {
	dir := t.TempDir()
	c := Client{AuthPath: filepath.Join(dir, "auth.json")}
	if err := c.save(credentials{AccessToken: "fixture", RefreshToken: "refresh", AccountID: "account"}); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "linked")
	if err := os.Link(c.AuthPath, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, err := c.load(); err == nil {
		t.Fatal("accepted hard-linked Codex credentials")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if _, err := c.load(); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(c.AuthPath, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	c.AuthPath = alias
	if _, err := c.load(); err == nil {
		t.Fatal("followed Codex credential symlink")
	}
}

func TestCodexLogoutRetriesRevocation(t *testing.T) {
	var calls atomic.Int32
	httpClient := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/revoke" || r.FormValue("token") != "old-refresh" || r.FormValue("client_id") != clientID {
			t.Error("unexpected revocation request")
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	dir := t.TempDir()
	c := Client{AuthPath: filepath.Join(dir, "codex-auth.json"), HTTP: httpClient, issuer: "http://issuer"}
	if err := c.save(credentials{AccountID: "fixture", AccessToken: "old-access", RefreshToken: "old-refresh"}); err != nil {
		t.Fatal(err)
	}
	first, err := c.Logout()
	if err != nil || !first.Deleted || !first.Unconfirmed || !first.RetryKept {
		t.Fatalf("failed revocation: %+v, %v", first, err)
	}
	queue := filepath.Join(dir, "chatgpt-revocations.json")
	info, err := os.Stat(queue)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("private queue: %v, %v", info, err)
	}
	if _, err := os.Stat(c.AuthPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("login still present", err)
	}
	second, err := c.Logout()
	if err != nil || second.Deleted || second.Unconfirmed || calls.Load() != 2 {
		t.Fatalf("retried revocation: %+v, %v", second, err)
	}
	if _, err := os.Stat(queue); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("queue still present", err)
	}
}

func TestDoctorCodexDoesNotRotateLogin(t *testing.T) {
	for _, expires := range []time.Duration{-time.Minute, 30 * time.Second, time.Hour} {
		var calls atomic.Int32
		client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "GET" || r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer "+syntheticToken(1) {
				t.Error("unexpected login refresh or model request")
			}
			w.WriteHeader(401)
		}))
		c := Client{Protocol: "codex", Model: "fixture", issuer: "http://issuer", BaseURL: "http://server", HTTP: client, AuthPath: filepath.Join(t.TempDir(), "auth.json")}
		cred := credentials{AccessToken: syntheticToken(1), RefreshToken: "r1", AccountID: "fixture-account", ExpiresAt: time.Now().Add(expires)}
		if err := c.save(cred); err != nil {
			t.Fatal(err)
		}
		_, err := c.DiagnosticCodexModels(context.Background())
		want := int32(1)
		if expires < 0 {
			want = 0
		}
		if err == nil || calls.Load() != want {
			t.Fatalf("expiry=%s requests=%d err=%v", expires, calls.Load(), err)
		}
		if got, err := c.load(); err != nil || got.AccessToken != cred.AccessToken || got.RefreshToken != cred.RefreshToken {
			t.Fatal("login changed")
		}
	}
}

func TestCodexInterruptedRefreshPersistsRotation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var exchanges atomic.Int32
	client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		cancel()
		if r.Context().Err() != nil {
			t.Error("refresh canceled after dispatch")
		}
		fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"next","expires_in":3600}`, syntheticToken(2))
	}))
	c := Client{Protocol: "codex", issuer: "http://issuer", AuthPath: filepath.Join(t.TempDir(), "auth.json"), HTTP: client}
	if err := c.save(credentials{AccessToken: syntheticToken(1), RefreshToken: "first", AccountID: "fixture-account"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.access(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	got, err := c.access(context.Background(), "")
	if err != nil || got.RefreshToken != "next" || got.AccessToken != syntheticToken(2) || exchanges.Load() != 1 {
		t.Fatal("rotation lost", err)
	}
}

func TestCodexTokenOptionalFields(t *testing.T) {
	exp := time.Now().Add(time.Hour).Unix()
	claims := fmt.Sprintf(`{"exp":%d,"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account"}}`, exp)
	jwt := "f." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".f"
	prev := credentials{AccountID: "fixture-account", RefreshToken: "first"}
	decode := func(extra string) (credentials, error) {
		return decodeCodexToken([]byte(fmt.Sprintf(`{"access_token":%q%s}`, jwt, extra)), prev)
	}
	got, err := decode("")
	if err != nil || got.ExpiresAt.Unix() != exp || got.RefreshToken != "first" {
		t.Fatal("missing fallback", err)
	}
	for _, extra := range []string{`,"refresh_token":null`, `,"refresh_token":""`, `,"expires_in":0`, `,"expires_in":null`, `,"expires_in":-1`, `,"expires_in":9223372036854775807`, `,"expires_in":1,"expires_in":3600`, `,"refresh_token":"\ud800"`} {
		if _, err := decode(extra); err == nil {
			t.Errorf("accepted %s", extra)
		}
	}
	for _, id := range []string{"", "a b", "a\n", "é", strings.Repeat("a", 1025)} {
		if validCodexAccount(id) {
			t.Error("accepted invalid account")
		}
	}
	if !validCodexAccount(strings.Repeat("~", 1024)) {
		t.Error("rejected maximum account")
	}
}
