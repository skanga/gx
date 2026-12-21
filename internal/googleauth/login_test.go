package googleauth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/testutil"
)

func TestBrowserLoginSavesValidatedAccount(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual_%t", manual), func(t *testing.T) { testLoginSavesValidatedAccount(t, manual) })
	}
}
func testLoginSavesValidatedAccount(t *testing.T, manual bool) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", dir)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	path := filepath.Join(dir, SessionFile)
	listener := testutil.NewPipeListener()
	tokenListener := testutil.NewPipeListener()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	exchanging := make(chan struct{})
	resume := make(chan struct{})
	nonce := make(chan string, 1)
	tokenServer := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if manual && r.FormValue("code") != "manual+code" {
			t.Error("incorrect pasted code")
		}
		if manual {
			close(exchanging)
			select {
			case <-resume:
			case <-ctx.Done():
				return
			}
		}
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
	lines := make(chan string)
	notices := make(chan string, 2)
	ui := LoginUI{Present: func(link string) { urls <- link }, Notice: func(s string) { notices <- s }, ReadLine: func(ctx context.Context) (string, error) {
		select {
		case s, ok := <-lines:
			if !ok {
				return "", io.EOF
			}
			return s, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}
	go func() {
		email, err := serveLogin(ctx, listener, "client", "secret", tokens, "http://token.test/token", path, ui, false)
		if err == nil && email != "user@example.test" {
			err = fmt.Errorf("unexpected connected email %q", email)
		}
		done <- err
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
	if manual {
		for _, bad := range []string{"bare-auth-code", q.Get("redirect_uri") + "?code=old&state=wrong"} {
			select {
			case lines <- bad:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			select {
			case msg := <-notices:
				if strings.Contains(msg, bad) {
					t.Fatal("echoed rejected callback")
				}
			case <-ctx.Done():
				t.Fatal("missing callback notice")
			}
		}
		select {
		case lines <- q.Get("redirect_uri") + "?code=manual%2Bcode&state=" + q.Get("state"):
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case <-exchanging:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		req, err := http.NewRequestWithContext(ctx, "GET", q.Get("redirect_uri")+"?code=duplicate&state="+q.Get("state"), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatal("browser replay accepted")
		}
		close(resume)
	} else {
		close(lines)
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

func TestConnectedNotice(t *testing.T) {
	notice := ConnectedNotice("Zoë\u202etest@a\x1b.example")
	want := "Google AI Ultra plan connected (Zoë test@a .example).\nRequests follow the Gemini API Unpaid Services Terms: https://ai.google.dev/gemini-api/terms#unpaid-services"
	if notice != want {
		t.Fatalf("unexpected notice %q", notice)
	}
}

func TestGoogleLoginChecksStorageBeforePresentingConsent(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	if err := os.Mkdir(filepath.Join(root, SessionFile), 0700); err != nil {
		t.Fatal(err)
	}
	id, secret := desktopClientID, desktopClientSecret
	desktopClientID, desktopClientSecret = "fixture", "fixture"
	defer func() { desktopClientID, desktopClientSecret = id, secret }()
	_, err = Login(context.Background(), LoginUI{Present: func(string) { t.Fatal("presented consent with unusable storage") }})
	if err == nil || !strings.Contains(err.Error(), "credential storage is unavailable") {
		t.Fatalf("sign-in error = %v", err)
	}
}

func TestGoogleSignInStorageAcceptsNewProfileWithoutCreatingIt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	dir := filepath.Join(root, "config", "gx")
	if err := checkSignInStorage(context.Background(), filepath.Join(dir, SessionFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("profile stat = %v", err)
	}
}

func TestGoogleSignInStorageChecksExistingSession(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	path := filepath.Join(root, SessionFile)
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := checkSignInStorage(ctx, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0600)
	if err := checkSignInStorage(ctx, path); err == nil {
		t.Fatal("accepted read-only session")
	}
}

func TestGooglePlanPresenceUsesFileMetadata(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	path := filepath.Join(root, SessionFile)
	if has, err := HasSession(); has || err != nil {
		t.Fatalf("missing file = %v, %v", has, err)
	}
	if err := os.WriteFile(path, []byte("invalid account payload"), 0600); err != nil {
		t.Fatal(err)
	}
	if has, err := UsePlan(""); !has || err != nil {
		t.Fatalf("existing record = %v, %v", has, err)
	}
	if _, err := PlanAccess(context.Background(), Access{}); err == nil {
		t.Fatal("used an invalid account to obtain a token")
	}
	for _, size := range []int64{0, recordLimit + 8193} {
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
		if has, err := HasSession(); has || err == nil {
			t.Fatalf("record of size %d = %v, %v", size, has, err)
		}
	}
}
