package provider

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/gateway"
	"gx/internal/googleauth"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

// The pinned fx checkout uses this public client ID for the Codex browser flow.
const clientID = "app_EMoamEEZ73f0CkXaXp7hrann"

var ErrLoginRequired = errors.New("Codex credentials are missing; run gx login codex")

var errRefreshRejected = errors.New("Codex refresh token was rejected; run gx login codex")

type credentials struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	AccountID    string    `json:"account_id"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (cred credentials) fingerprint() string {
	if cred.AccessToken == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(cred.AccountID+"\x00"+cred.AccessToken)))
}

type subscriptionAccountKey struct{}

// WithSubscriptionAccount keeps a retried request bound to the account that sent it.
func WithSubscriptionAccount(ctx context.Context, account string) context.Context {
	return context.WithValue(ctx, subscriptionAccountKey{}, account)
}

func subscriptionSignInExpired(protocol string, cred credentials, err error) *SignInExpired {
	return &SignInExpired{httpFailure: httpFailure{status: 401, detail: err.Error()}, Provider: protocol, Account: cred.AccountID, Fingerprint: cred.fingerprint(), cause: err}
}

// StoredSubscriptionLoginChanged checks the saved login without refreshing its token.
func (c *Client) StoredSubscriptionLoginChanged(previous, account string) bool {
	if c.grok() {
		access, err := gateway.LocalGrokCredential()
		cred := credentials{AccountID: access.Account, AccessToken: access.Token}
		return err == nil && (account == "" || account == access.Account) && time.Until(access.Expires) > time.Minute && cred.fingerprint() != previous
	}
	cred, err := c.load()
	return err == nil && (account == "" || account == cred.AccountID) && time.Until(cred.ExpiresAt) > time.Minute && cred.fingerprint() != previous
}

func (c *Client) authURL(path string) string {
	if c.issuer != "" {
		return c.issuer + path
	}
	return "https://auth.openai.com" + path
}

// lock serializes token rotation across gx processes, including after a restart.
func (c *Client) lock(ctx context.Context) (func(), error) {
	if c.AuthPath == "" {
		return nil, errors.New("credential path is required")
	}
	if err := os.MkdirAll(filepath.Dir(c.AuthPath), 0700); err != nil {
		return nil, err
	}
	for {
		file, err := filelock.Try(c.AuthPath + ".lock")
		if err == nil {
			return func() { file.Close() }, nil
		}
		if !errors.Is(err, filelock.ErrBusy) {
			return nil, fmt.Errorf("cannot lock Codex credential store: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

// CheckSelectionAuth resolves credentials before a provider becomes active.
func (c *Client) CheckSelectionAuth(ctx context.Context) error {
	if c.HostCredentials {
		return nil
	}
	if c.Connection != nil {
		for _, h := range c.Connection.Sends {
			if os.Getenv(h.Env) == "" {
				return errors.New("set " + h.Env)
			}
		}
		if len(c.Connection.Command) > 0 {
			_, err := c.helperCredential(ctx)
			return err
		}
		return nil
	}
	if c.grok() {
		_, err := gateway.GrokCredential(ctx, "", "")
		return err
	}
	if c.Protocol == "gateway" || c.google() {
		if status := c.LocalAuth(); status.Help != "" {
			return errors.New(status.Help)
		}
	}
	if c.Protocol != "codex" || c.APIKey != "" {
		return nil
	}
	if c.baseURL() != codexBase {
		return errors.New("subscription credentials require the Codex endpoint")
	}
	_, err := c.access(ctx, "")
	if errors.Is(err, errRefreshRejected) {
		return ErrLoginRequired
	}
	return err
}

type AuthStatus struct {
	Team                 string
	Source               string
	Refreshable, Expired bool
	Help                 string
}

// LocalAuth reports the configured credential source without refreshing it.
func (c *Client) LocalAuth() AuthStatus {
	if c.claudeCLI() {
		if _, err := exec.LookPath("claude"); err != nil {
			return AuthStatus{Source: "missing", Help: claudeInstall}
		}
		return AuthStatus{Source: "Claude Code CLI"}
	}
	if c.copilot() {
		if _, err := exec.LookPath("copilot"); err != nil {
			return AuthStatus{Source: "missing", Help: copilotInstall}
		}
		return AuthStatus{Source: "GitHub Copilot CLI"}
	}
	if c.HostCredentials {
		return AuthStatus{Source: "host"}
	}
	if c.Connection != nil {
		if len(c.Connection.Command) > 0 {
			return AuthStatus{Source: "command"}
		}
		for _, h := range c.Connection.Sends {
			if os.Getenv(h.Env) == "" {
				return AuthStatus{Source: "missing", Help: "set " + h.Env}
			}
		}
		if len(c.Connection.Sends) > 0 {
			return AuthStatus{Source: "API key"}
		}
		return AuthStatus{Source: "none"}
	}
	if c.grok() {
		access, err := gateway.LocalGrokCredential()
		if err != nil {
			return AuthStatus{Source: "missing", Help: err.Error()}
		}
		return AuthStatus{Source: "Grok subscription", Refreshable: true, Expired: !access.Expires.After(time.Now())}
	}
	if c.Protocol == "gateway" {
		status, err := gateway.LocalCredentialStatus()
		if err != nil {
			return AuthStatus{Source: "unavailable", Help: err.Error()}
		}
		if status.Source != "missing" {
			return AuthStatus{Source: status.Source, Team: status.Team, Refreshable: status.Refreshable, Expired: status.Expired}
		}
		return AuthStatus{Source: "missing", Help: "set AI_GATEWAY_API_KEY or VERCEL_OIDC_TOKEN, or run gx login vercel --api-key"}
	}
	if c.google() {
		has, err := googleauth.PlanStatus(c.GoogleCredentialSource)
		if errors.Is(err, googleauth.ErrDamagedSession) {
			return AuthStatus{Source: "missing", Help: err.Error()}
		}
		if err != nil {
			return AuthStatus{Source: "unavailable", Help: err.Error()}
		}
		if has {
			return AuthStatus{Source: "Google AI Ultra plan", Refreshable: true}
		}
	}
	if c.APIKey != "" {
		return AuthStatus{Source: "API key"}
	}
	if c.google() {
		source, err := gateway.GeminiKeyStatus(context.Background())
		if err != nil {
			return AuthStatus{Source: "unavailable", Help: err.Error()}
		}
		if source == "missing" {
			return AuthStatus{Source: source, Help: googleAuthHelp}
		}
		return AuthStatus{Source: source}
	}
	if c.Protocol != "codex" {
		return AuthStatus{Source: "none"}
	}
	cred, err := c.load()
	if errors.Is(err, ErrLoginRequired) {
		return AuthStatus{Source: "missing", Help: "run gx login codex"}
	}
	if err != nil {
		return AuthStatus{Source: "unavailable"}
	}
	return AuthStatus{Source: "Codex subscription", Refreshable: true, Expired: !cred.ExpiresAt.After(time.Now())}
}

func (a AuthStatus) String() string {
	parts := []string{a.Source}
	if a.Expired {
		parts = append(parts, "expired")
	}
	if a.Refreshable {
		parts = append(parts, "refreshable")
	}
	if a.Help != "" {
		parts = append(parts, a.Help)
	}
	return strings.Join(parts, " · ")
}

func validCodexAccount(account string) bool {
	if len(account) == 0 || len(account) > 1024 {
		return false
	}
	for i := range len(account) {
		if account[i] < 0x21 || account[i] > 0x7e {
			return false
		}
	}
	return true
}

func (c *Client) load() (credentials, error) {
	var cred credentials
	if c.AuthPath == "" {
		return cred, ErrLoginRequired
	}
	// Accept profile directory aliases, including the standard macOS temp path.
	// Resolve the directory only, then pin the credential file for the whole read.
	abs, err := filepath.Abs(c.AuthPath)
	if err != nil {
		return cred, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if errors.Is(err, os.ErrNotExist) {
		return cred, ErrLoginRequired
	}
	if err != nil {
		return cred, err
	}
	f, err := safepath.OpenSessionFile(filepath.Join(dir, filepath.Base(abs)))
	if errors.Is(err, os.ErrNotExist) {
		return cred, ErrLoginRequired
	}
	if err != nil {
		return cred, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return cred, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return cred, errors.New("credential file must be a private regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	defer clear(data)
	if err != nil {
		return cred, err
	}
	if len(data) > 1<<20 || !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 32) || json.Unmarshal(data, &cred) != nil || cred.AccessToken == "" || cred.RefreshToken == "" || !validCodexAccount(cred.AccountID) {
		return credentials{}, errors.New("invalid Codex credential file")
	}
	return cred, nil
}

func (c *Client) save(cred credentials) error {
	if !validCodexAccount(cred.AccountID) {
		return errors.New("invalid Codex account claim")
	}
	file, err := os.CreateTemp(filepath.Dir(c.AuthPath), ".gx-auth-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = json.NewEncoder(file).Encode(cred); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(file.Name(), c.AuthPath); err != nil {
		return err
	}
	return filelock.SyncDir(filepath.Dir(c.AuthPath))
}
func (c *Client) access(ctx context.Context, rejected string) (credentials, error) {
	unlock, err := c.lock(ctx)
	if err != nil {
		return credentials{}, err
	}
	defer unlock()
	cred, err := c.load()
	if err != nil {
		return credentials{}, err
	}
	if account, _ := ctx.Value(subscriptionAccountKey{}).(string); account != "" && account != cred.AccountID {
		return credentials{}, ErrLoginRequired
	}
	if cred.AccessToken != rejected && time.Until(cred.ExpiresAt) > time.Minute {
		return cred, nil
	}
	body, _ := json.Marshal(object{"grant_type": "refresh_token", "client_id": clientID, "refresh_token": cred.RefreshToken})
	if err := ctx.Err(); err != nil {
		return credentials{}, err
	}
	// Once sent, a refresh can consume the old token even if the turn is
	// interrupted. Finish the bounded exchange and save under the same lock.
	rotated, err := c.token(context.WithoutCancel(ctx), "application/json", string(body), cred)
	if err != nil {
		if errors.Is(err, errRefreshRejected) {
			if removeErr := os.Remove(c.AuthPath); removeErr != nil {
				return credentials{}, removeErr
			}
			return credentials{AccountID: cred.AccountID}, err
		}
		return credentials{}, err
	}
	if err = c.save(rotated); err != nil {
		return credentials{}, err
	}
	if err := ctx.Err(); err != nil {
		return credentials{}, err
	}
	return rotated, nil
}

func (c *Client) token(ctx context.Context, contentType, body string, previous credentials) (credentials, error) {
	var zero credentials
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", c.authURL("/oauth/token"), strings.NewReader(body))
	if err != nil {
		return zero, errors.New("invalid token endpoint")
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, errors.New("Codex token exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if previous.RefreshToken != "" && (resp.StatusCode == 400 || resp.StatusCode == 401) {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
			for _, code := range []string{"invalid_grant", "refresh_token_expired", "refresh_token_reused", "refresh_token_invalidated"} {
				if strings.Contains(string(body), fmt.Sprintf("%q", code)) {
					return zero, errRefreshRejected
				}
			}
		}
		return zero, fmt.Errorf("Codex token exchange returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return zero, errors.New("Codex token response interrupted")
	}
	defer clear(data)
	return decodeCodexToken(data, previous)
}

func decodeCodexToken(data []byte, previous credentials) (credentials, error) {
	var zero credentials
	invalid := errors.New("invalid Codex token response")
	if previous.RefreshToken != "" {
		invalid = errRefreshRejected
	}
	var fields map[string]json.RawMessage
	if len(data) > 1<<20 || !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 32) || json.Unmarshal(data, &fields) != nil {
		return zero, errors.New("malformed Codex token response")
	}
	var access string
	if json.Unmarshal(fields["access_token"], &access) != nil || access == "" {
		return zero, invalid
	}
	refresh := previous.RefreshToken
	if raw, ok := fields["refresh_token"]; ok {
		var value string
		if json.Unmarshal(raw, &value) != nil || value == "" {
			return zero, invalid
		}
		refresh = value
	}
	parts := strings.Split(access, ".")
	if len(parts) != 3 {
		return zero, invalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	defer clear(raw)
	var claims struct {
		Auth struct {
			Account string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
		Exp int64 `json:"exp"`
	}
	if err != nil || !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 32) || json.Unmarshal(raw, &claims) != nil || !validCodexAccount(claims.Auth.Account) {
		return zero, invalid
	}
	if previous.AccountID != "" && previous.AccountID != claims.Auth.Account {
		return zero, fmt.Errorf("Codex account changed during refresh: %w", errRefreshRejected)
	}
	now := time.Now()
	expiry := time.Unix(claims.Exp, 0)
	if lifetime, ok := fields["expires_in"]; ok {
		var seconds int64
		if json.Unmarshal(lifetime, &seconds) != nil || seconds <= 0 || seconds >= (1<<32) {
			return zero, invalid
		}
		expiry = now.Add(time.Duration(seconds) * time.Second)
	}
	if refresh == "" || !expiry.After(now) || expiry.Year() > 9999 {
		return zero, invalid
	}
	return credentials{AccessToken: access, RefreshToken: refresh, AccountID: claims.Auth.Account, ExpiresAt: expiry}, nil
}

func randomSecret() (string, error) {
	var b [32]byte
	_, err := rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:]), err
}

// Login presents an authorization URL and waits for the loopback PKCE callback.
func (c *Client) Login(ctx context.Context, present func(string)) error {
	if c.AuthPath == "" || present == nil {
		return errors.New("sign-in needs a credential path and a browser URL display")
	}
	verifier, err := randomSecret()
	if err != nil {
		return err
	}
	state, err := randomSecret()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var ln net.Listener
	ports := []string{"1455", "1457"}
	if c.issuer != "" {
		ports = []string{"0"}
	}
	listen := net.Listen
	if c.listen != nil {
		listen = c.listen
	}
	for _, port := range ports {
		ln, err = listen("tcp4", "127.0.0.1:"+port)
		if err == nil {
			break
		}
	}
	if err != nil {
		return errors.New("Codex sign-in callback ports unavailable")
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://localhost:%d/auth/callback", ln.Addr().(*net.TCPAddr).Port)
	hash := sha256.Sum256([]byte(verifier))
	query := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect}, "scope": {"openid profile email offline_access api.connectors.read api.connectors.invoke"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "code_challenge_method": {"S256"}, "id_token_add_organizations": {"true"}, "codex_cli_simplified_flow": {"true"}, "state": {state}, "originator": {"gx"}}
	type callback struct {
		code   string
		denied bool
	}
	result := make(chan callback, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		values := r.URL.Query()
		if r.URL.Path != "/auth/callback" || r.Method != "GET" || subtle.ConstantTimeCompare([]byte(values.Get("state")), []byte(state)) != 1 {
			http.Error(w, "Invalid callback.", 400)
			return
		}
		value := callback{code: values.Get("code"), denied: values.Get("error") != ""}
		if value.code == "" && !value.denied {
			http.Error(w, "Missing code.", 400)
			return
		}
		select {
		case result <- value:
			io.WriteString(w, "Return to gx to see the sign-in result.")
		default:
			http.Error(w, "Callback already received.", 409)
		}
	})
	srv := http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ln) }()
	defer srv.Close()
	present(c.authURL("/oauth/authorize") + "?" + query.Encode())
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-stopped:
		return errors.New("sign-in callback server stopped")
	case value := <-result:
		if value.denied {
			return errors.New("Codex sign-in declined")
		}
		form := url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {value.code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
		unlock, err := c.lock(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		cred, err := c.token(ctx, "application/x-www-form-urlencoded", form.Encode(), credentials{})
		if err != nil {
			return err
		}
		if err := c.save(cred); err != nil {
			return err
		}
		// A failed cleanup can be retried without losing the new login.
		c.processCodexSignOut(ctx, false, cred, nil)
		return nil
	}
}

func (c *Client) processCodexSignOut(ctx context.Context, logout bool, cred credentials, readErr error) (gateway.LogoutResult, error) {
	if errors.Is(readErr, ErrLoginRequired) {
		readErr = os.ErrNotExist
	}
	queue := filepath.Join(filepath.Dir(c.AuthPath), "chatgpt-revocations.json")
	return gateway.ProcessSubscriptionSignOut(ctx, c.AuthPath, queue, logout, cred.AccessToken, cred.RefreshToken, readErr, c.revokeCodex)
}

func (c *Client) Logout() (gateway.LogoutResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unlock, err := c.lock(ctx)
	if err != nil {
		return gateway.LogoutResult{}, err
	}
	defer unlock()
	cred, err := c.load()
	return c.processCodexSignOut(ctx, true, cred, err)
}

func (c *Client) revokeCodex(ctx context.Context, refresh string) error {
	form := url.Values{"client_id": {clientID}, "token": {refresh}, "token_type_hint": {"refresh_token"}}
	req, err := http.NewRequestWithContext(ctx, "POST", c.authURL("/oauth/revoke"), strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("credentials removed locally; invalid revocation endpoint")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return errors.New("credentials removed locally; revocation request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("credentials removed locally; revocation returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// SubscriptionUsage uses the selected account's saved token. Account usage must
// only go to ChatGPT, independently of the model API base URL.
func (c *Client) SubscriptionUsage(ctx context.Context, period string, progress gateway.UsageProgress) gateway.UsageReport {
	cred, err := c.load()
	if err == nil && !cred.ExpiresAt.After(time.Now()) {
		cred, err = c.access(ctx, "")
	}
	if err != nil {
		reason := "refresh_needed"
		if errors.Is(err, ErrLoginRequired) {
			reason = "no_gateway_sign_in"
		}
		return gateway.UsageReport{Kind: "usage", Schema: 2, Period: period, Source: "ai_gateway", Status: "unavailable", Reason: &reason, Models: []gateway.ModelUsage{}}
	}
	r := gateway.FetchCodexUsage(ctx, period, cred.AccessToken, cred.AccountID, progress)
	if r.Reason != nil && *r.Reason == "refused" && ctx.Err() == nil {
		updated, err := c.load()
		if err == nil && updated.AccountID == cred.AccountID && updated.AccessToken != cred.AccessToken && updated.ExpiresAt.After(time.Now()) {
			return gateway.FetchCodexUsage(ctx, period, updated.AccessToken, updated.AccountID, progress)
		}
	}
	return r
}

// UsageIdentity partitions terminal snapshots when a login or provider changes.
func (c *Client) UsageIdentity() [32]byte {
	id := c.Protocol
	if c.grok() {
		if a, err := gateway.LocalGrokCredential(); err == nil {
			id += "\x00" + a.Account
		}
	}
	switch c.Protocol {
	case "codex":
		if cred, err := c.load(); err == nil {
			id += "\x00" + cred.AccountID + "\x00" + cred.AccessToken
		}
	case "gateway":
		a := gateway.LocalRequestAuth()
		return a.Fingerprint()
	}
	return sha256.Sum256([]byte(id))
}

func (c *Client) Usage(ctx context.Context, period string, progress gateway.UsageProgress) gateway.UsageReport {
	if c.Protocol == "codex" {
		return c.SubscriptionUsage(ctx, period, progress)
	}
	if c.grok() {
		if path, err := gateway.ProfileKeyPath("grok-auth.json"); err == nil {
			return gateway.FetchGrokUsage(ctx, filepath.Dir(path), period, progress)
		}
	}
	return gateway.FetchUsage(ctx, period, c.Protocol, progress)
}
