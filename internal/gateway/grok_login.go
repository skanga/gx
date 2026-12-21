package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

const grokIssuer = "https://auth.x.ai"

func GrokLogin(ctx context.Context, present func(string), readLine func(context.Context) (string, error)) error {
	path, err := ProfileKeyPath("grok-auth.json")
	if err != nil {
		return err
	}
	if err := safepath.CheckLoginFile(path); err != nil {
		return fmt.Errorf("Grok sign-in credential storage is unavailable: %w", err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("Grok sign-in callback listener unavailable")
	}
	return grokBrowserLogin(ctx, ln, path, present, readLine)
}

type grokCallback struct {
	code  string
	err   error
	reply chan error
}

func grokBrowserLogin(parent context.Context, ln net.Listener, path string, present func(string), readLine func(context.Context) (string, error)) error {
	defer ln.Close()
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	var entropy [64]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return err
	}
	enc := base64.RawURLEncoding
	verifier, state := enc.EncodeToString(entropy[:32]), enc.EncodeToString(entropy[32:])
	hash := sha256.Sum256([]byte(verifier))
	redirect := "http://" + ln.Addr().String() + "/callback"
	query := url.Values{"client_id": {grokClientID}, "state": {state}, "response_type": {"code"}, "scope": {"openid profile email offline_access grok-cli:access api:access"}, "redirect_uri": {redirect}, "code_challenge_method": {"S256"}, "code_challenge": {enc.EncodeToString(hash[:])}, "referrer": {"gx"}}
	inputs := make(chan grokCallback)
	done := make(chan struct{})
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet || r.Host != ln.Addr().String() || r.URL.EscapedPath() != "/callback" {
			http.NotFound(w, r)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q["state"]) != 1 || q.Get("state") == "" {
			http.Error(w, "Invalid sign-in callback.", 400)
			return
		}
		event := grokCallback{code: q.Get("code"), reply: make(chan error, 1)}
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			event.err = errors.New("Grok sign-in state does not match this browser login")
		} else if q.Get("error") != "" {
			event.err = errors.New("Grok sign-in declined")
		} else if len(q["code"]) != 1 || !validGrokCode(event.code) {
			http.Error(w, "Invalid sign-in code.", 400)
			return
		}
		select {
		case inputs <- event:
		case <-done:
			http.Error(w, "Sign-in already finished.", 409)
			return
		case <-r.Context().Done():
			return
		}
		// The browser sees success only after the grant is saved.
		if err := <-event.reply; err != nil {
			http.Error(w, "Grok sign-in failed. Return to gx.", 400)
			return
		}
		fmt.Fprintln(w, "Signed in to Grok. Return to gx.")
	})
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ln) }()
	defer func() {
		close(done)
		stopCtx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if srv.Shutdown(stopCtx) != nil {
			srv.Close()
		}
	}()
	present(grokIssuer + "/oauth2/authorize?" + query.Encode())
	if readLine != nil {
		go func() {
			line, err := readLine(ctx)
			line = strings.TrimSpace(line)
			if errors.Is(err, io.EOF) {
				if line == "" {
					return
				}
				err = nil
			}
			if err == nil && !validGrokCode(line) {
				err = errors.New("invalid Grok authorization code")
			}
			select {
			case inputs <- grokCallback{code: line, err: err}:
			case <-done:
			}
		}()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-stopped:
		return err
	case event := <-inputs:
		err := event.err
		if err == nil {
			err = exchangeGrokLogin(ctx, path, event.code, verifier, redirect)
		}
		if event.reply != nil {
			event.reply <- err
		}
		return err
	}
}

func validGrokCode(s string) bool { return len(s) <= 4096 && validKey([]byte(s)) }

var errInvalidGrokResponse = errors.New("invalid Grok sign-in response")
var errGrokGrantRejected = errors.New("Grok refresh grant rejected")

func grokJSON(ctx context.Context, method, endpoint string, form url.Values, bearer string, dst any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, grokIssuer+endpoint, body)
	if err != nil {
		return err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := gatewayHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponse+1))
	defer clear(data)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if form.Get("grant_type") == "refresh_token" && bytes.Contains(data, []byte(`"invalid_grant"`)) {
			return errGrokGrantRejected
		}
		return fmt.Errorf("Grok sign-in failed (HTTP %d)", resp.StatusCode)
	}
	if len(data) > maxOAuthResponse || !json.Valid(data) {
		return errors.New("could not read Grok sign-in response")
	}
	if json.Unmarshal(data, dst) != nil {
		return errInvalidGrokResponse
	}
	return nil
}

// Only inspect claims in the token obtained directly from the issuer. xAI
// does not expose a personal userinfo subject for a Team grant.
func grokTeamID(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) == 3 {
		data, err := base64.RawURLEncoding.DecodeString(parts[1])
		defer clear(data)
		var claims map[string]json.RawMessage
		if err == nil && json.Unmarshal(data, &claims) == nil {
			field := func(snake, camel string) string {
				raw, ok := claims[snake]
				if !ok {
					raw = claims[camel]
				}
				var s string
				_ = json.Unmarshal(raw, &s)
				return s
			}
			if field("principal_type", "principalType") == "Team" {
				id := field("principal_id", "principalId")
				if len(id) > 1024 || !validKey([]byte(id)) {
					return "", errors.New("invalid Grok team identity")
				}
				return id, nil
			}
		}
	}
	return "", nil
}

func grokAccountID(ctx context.Context, token string) (string, error) {
	if team, err := grokTeamID(token); team != "" || err != nil {
		return team, err
	}
	var user struct{ Sub string }
	if err := grokJSON(ctx, "GET", "/oauth2/userinfo", nil, token, &user); err != nil {
		return "", err
	}
	if len(user.Sub) > 1024 || !validKey([]byte(user.Sub)) {
		return "", errors.New("invalid Grok account identity")
	}
	return user.Sub, nil
}

func exchangeGrokLogin(ctx context.Context, path, code, verifier, redirect string) (err error) {
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {grokClientID}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {redirect}}
	var grant tokenGrant
	if err = grokJSON(ctx, "POST", "/oauth2/token", form, "", &grant); err != nil {
		return err
	}
	if !validPendingToken(grant.Refresh) {
		return errors.New("missing or invalid Grok refresh token")
	}
	// Keep an unused grant if identity lookup, cancellation or persistence
	// prevents sign-in. Retry checks the current login before revoking it.
	defer func() {
		if err == nil {
			return
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		lock, lockErr := filelock.ForPath(cleanup, path)
		if lockErr != nil {
			err = errors.Join(err, lockErr)
			return
		}
		defer lock.Close()
		_, queueErr := KeepPendingToken(filepath.Join(filepath.Dir(path), "grok-revocations.json"), grant.Refresh)
		err = errors.Join(err, queueErr)
	}()
	now := time.Now().UnixMilli()
	if grant.Expires <= 0 || grant.Expires > (math.MaxInt64-now)/1000 || !validKey([]byte(grant.Access)) {
		return errors.New("invalid Grok token response")
	}
	account, err := grokAccountID(ctx, grant.Access)
	if err != nil {
		return err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	expiry := now + grant.Expires*1000
	data, err := json.Marshal(grokSession{Version: 1, Token: grant.Access, Refresh: grant.Refresh, Account: account, Expires: &expiry})
	if err != nil {
		return err
	}
	defer clear(data)
	if err := safepath.CheckLoginFile(path); err != nil {
		return err
	}
	return WritePrivateFile(path, data)
}
