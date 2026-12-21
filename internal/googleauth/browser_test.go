package googleauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestBrowserRequest(t *testing.T) {
	flow, err := prepareBrowser("client", "secret", 1234)
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(flow.authorizationURL(false))
	if err != nil {
		t.Fatal(err)
	}
	q := link.Query()
	hash := sha256.Sum256([]byte(flow.grant.Verifier))
	if link.Scheme != "https" || link.Host != "accounts.google.com" || link.Path != "/o/oauth2/v2/auth" || q.Get("client_id") != "client" || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(hash[:]) || q.Get("scope") != "openid email profile "+requiredScope || q.Get("nonce") != flow.grant.Nonce || q.Get("state") != flow.state || q.Get("redirect_uri") != "http://127.0.0.1:1234/oauth2callback" || strings.Contains(link.String(), "secret") {
		t.Fatal("invalid Google authorization URL")
	}
	next, err := prepareBrowser("client", "secret", 1234)
	if err != nil {
		t.Fatal(err)
	}
	if next.state == flow.state || next.grant.Nonce == flow.grant.Nonce || next.grant.Verifier == flow.grant.Verifier || flow.grant.Nonce == flow.state {
		t.Fatal("reused browser challenge")
	}
	valid := flow.grant.Redirect + "?state=" + flow.state + "&code=4%2Fhello%2Bthere"
	for _, bad := range []string{strings.Replace(valid, "1234", "1235", 1), strings.Replace(valid, "127.0.0.1", "localhost", 1), strings.Replace(valid, "127.0.0.1", "foo@127.0.0.1", 1), valid + "#", valid + "&code=x", valid + "&error=access_denied", strings.Replace(valid, flow.state, "wrong", 1), strings.Replace(valid, "/oauth2callback", "/%6fauth2callback", 1)} {
		if _, err := flow.callbackCode(bad); err == nil {
			t.Fatal("accepted invalid callback")
		}
	}
	if code, err := flow.callbackCode(" \t" + valid + "\n"); err != nil || code != "4/hello+there" {
		t.Fatal("valid callback failed", err)
	}
}

func TestGoogleConsentRetry(t *testing.T) {
	for _, answer := range []bool{false, true} {
		confirmations, calls := 0, 0
		ui := LoginUI{ConfirmConsent: func(context.Context) (bool, error) { confirmations++; return answer, nil }}
		_, err := loginWithConsent(context.Background(), ui, func(force bool) (string, error) {
			calls++
			f, err := prepareBrowser("client", "secret", 5432)
			if err != nil {
				return "", err
			}
			u, err := url.Parse(f.authorizationURL(force))
			if err != nil {
				return "", err
			}
			if (u.Query().Get("prompt") == "consent") != (calls == 2) {
				t.Fatal("wrong consent prompt")
			}
			return "", errScopeMissing
		})
		expected := 1
		if answer {
			expected++
		}
		if !errors.Is(err, errScopeMissing) || calls != expected || confirmations != 1 {
			t.Fatal("unexpected consent retries", calls, confirmations, err)
		}
	}
}
