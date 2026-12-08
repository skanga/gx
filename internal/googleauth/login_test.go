package googleauth

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"gx/internal/testutil"
)

func TestBrowserLoginSavesValidatedAccount(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", dir)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	path := filepath.Join(dir, SessionFile)
	listener := testutil.NewPipeListener()
	tokenListener := testutil.NewPipeListener()
	nonce := make(chan string, 1)
	tokenServer := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("DPoP-Nonce", "refresh-nonce")
		w.Write(tokenResponse(t, func(token, claims map[string]any) {
			token["expires_in"] = 3600
			claims["nonce"] = <-nonce
			claims["exp"] = time.Now().Unix() + 30
		}))
	})}
	go tokenServer.Serve(tokenListener)
	defer tokenServer.Close()
	tokens := &http.Client{Transport: &http.Transport{DialContext: tokenListener.Dial}}
	browser := &http.Client{Transport: &http.Transport{DialContext: listener.Dial}}
	defer browser.CloseIdleConnections()
	defer tokens.CloseIdleConnections()
	urls := make(chan string, 1)
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		done <- serveLogin(ctx, listener, "client", "secret", tokens, "http://token.test/token", path, func(link string) { urls <- link })
	}()
	var raw string
	select {
	case raw = <-urls:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	link, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := link.Query()
	nonce <- q.Get("nonce")
	for _, test := range []struct {
		query  string
		status int
	}{{"?code=ignore&state=wrong", 404}, {"?code=code&state=" + q.Get("state"), 200}} {
		r, err := browser.Get(q.Get("redirect_uri") + test.query)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != test.status {
			t.Fatalf("status %d", r.StatusCode)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	record, err := loadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	saved := record.Accounts[record.Active]
	if saved.AccessToken != "secret-a" || saved.RefreshToken != "secret-r" || saved.Subject != "account:123" || saved.DPoPNonce != "refresh-nonce" || len(saved.PrivateKey) != 43 {
		t.Fatal("incomplete stored account")
	}
	if access, err := PlanAccess(ctx, Access{}); err != nil || access.Token != "secret-a" {
		t.Fatal("cannot load account after login", err)
	}
	if notice, err := Logout(ctx); err != nil || notice != "Signed out of Google AI Ultra plan on this device." {
		t.Fatal(notice, err)
	}
	if access, err := PlanAccess(ctx, Access{}); err != nil || access.Token != "" {
		t.Fatal("logout retained access", err)
	}
}
