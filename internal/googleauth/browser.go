package googleauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

type browserFlow struct {
	grant     codeExchange
	state     string
	exchanged atomic.Bool
}

func prepareBrowser(clientID, secret string, port int) (*browserFlow, error) {
	if clientID == "" || secret == "" {
		return nil, errClientUnavailable
	}
	if port < 1 || port > 65535 {
		return nil, errors.New("invalid Google callback port")
	}
	// Use separate random values for state, the PKCE verifier, and the ID-token nonce.
	var entropy [96]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, err
	}
	defer clear(entropy[:])
	encode := base64.RawURLEncoding.EncodeToString
	return &browserFlow{
		state: encode(entropy[:32]),
		grant: codeExchange{
			ClientID: clientID, ClientSecret: secret,
			Verifier: encode(entropy[32:64]), Nonce: encode(entropy[64:]),
			Redirect: fmt.Sprintf("http://127.0.0.1:%d/oauth2callback", port),
		},
	}, nil
}

func (f *browserFlow) authorizationURL(forceConsent bool) string {
	challenge := sha256.Sum256([]byte(f.grant.Verifier))
	q := url.Values{
		"client_id":             {f.grant.ClientID},
		"redirect_uri":          {f.grant.Redirect},
		"response_type":         {"code"},
		"scope":                 {"openid email profile " + requiredScope},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"state":                 {f.state},
		"nonce":                 {f.grant.Nonce},
	}
	if forceConsent {
		q.Set("prompt", "consent")
	}
	return "https://accounts.google.com/o/oauth2/v2/auth?" + q.Encode()
}

var errClientUnavailable = errors.New("this build has no Google client secret, so it cannot sign in with Google. Use gx login google --api-key.")
var errCallbackReplay = errors.New("Google callback already received")
var errCallback = errors.New("paste the full Google callback URL from your browser")
var errCallbackState = errors.New("Google sign-in state could not be verified")

func (f *browserFlow) callbackCode(input string) (string, error) {
	raw := strings.Trim(input, " \t\r\n")
	if len(raw) > 4096 || strings.Contains(raw, "#") || strings.IndexFunc(raw, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return "", errCallback
	}
	base, query, ok := strings.Cut(raw, "?")
	if !ok || !strings.EqualFold(base, f.grant.Redirect) || !strings.HasSuffix(base, "/oauth2callback") {
		return "", errCallback
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return "", errCallback
	}
	if len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.state)) != 1 {
		return "", errCallbackState
	}
	if values, ok := q["error"]; ok {
		if len(values) == 1 && values[0] == "access_denied" {
			return "", errors.New("Google sign-in was canceled")
		}
		return "", errors.New("Google authorization failed")
	}
	if len(q["code"]) != 1 || q.Get("code") == "" {
		return "", errCallback
	}
	return q.Get("code"), nil
}

func (f *browserFlow) exchangeCallback(ctx context.Context, client *http.Client, endpoint, callback string, now time.Time) (*exchangeResult, error) {
	code, err := f.callbackCode(callback)
	if errors.Is(err, errCallbackState) || errors.Is(err, errCallback) {
		return nil, err
	}
	if !f.exchanged.CompareAndSwap(false, true) {
		return nil, errCallbackReplay
	}
	if err != nil {
		return nil, err
	}
	grant := f.grant
	grant.Code = code
	return exchangeCode(ctx, client, endpoint, grant, now)
}
