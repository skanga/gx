package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gx/internal/filelock"
)

// Sessions in different workspaces may share a profile or mod login.
func lockLogin(ctx context.Context, storage, cwd string, s Server) (*os.File, error) {
	root, err := filepath.Abs(storage)
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if s.Source != "project" {
		cwd = ""
	}
	address := s.endpoint
	if address == "" {
		address = s.target
	}
	key, err := json.Marshal([]string{root, cwd, s.Mod, s.Name, address})
	if err != nil {
		return nil, err
	}
	return filelock.ForPath(ctx, string(key))
}

func requestAccess(ctx context.Context, storage, cwd string, s Server) (savedAccess, error) {
	c, encoded, err := readGrant(ctx, storage, cwd, s)
	if err != nil {
		return savedAccess{}, err
	}
	if !c.refreshDue() {
		return savedAccess{c.usableAccess(), sha256.Sum256([]byte(encoded))}, nil
	}
	return renewAccess(ctx, storage, cwd, s, "")
}

type savedAccess struct {
	token          string
	credentialHash [sha256.Size]byte
}

// A different saved access token may already have replaced the rejected one
// while this process was waiting for the shared login lock.
func renewAccess(parent context.Context, storage, cwd string, s Server, rejected string) (savedAccess, error) {
	ctx, stop := context.WithTimeout(parent, 30*time.Second)
	defer stop()
	lock, err := lockLogin(ctx, storage, cwd, s)
	if err != nil {
		return savedAccess{}, err
	}
	defer lock.Close()
	c, encoded, err := readGrant(ctx, storage, cwd, s)
	if err != nil {
		return savedAccess{}, err
	}
	if rejected != "" && c.Access == rejected && c.Refresh == "" {
		return savedAccess{credentialHash: sha256.Sum256([]byte(encoded))}, nil
	}
	if (rejected == "" || c.Access != rejected) && !c.refreshDue() {
		return savedAccess{c.usableAccess(), sha256.Sum256([]byte(encoded))}, nil
	}
	update, err := c.refresh(ctx, encoded)
	if err != nil && !errors.Is(err, errRefreshRefused) {
		if parent.Err() != nil {
			return savedAccess{}, parent.Err()
		}
		return savedAccess{}, grantChallenge{errRefreshUnavailable, sha256.Sum256([]byte(encoded))}
	}
	edit := credentialEdit{expected: &encoded, replacement: update}
	_, found, storeErr := storedCredential(context.WithoutCancel(ctx), storage, cwd, s, &edit)
	if storeErr != nil {
		return savedAccess{}, storeErr
	}
	if !found {
		return savedAccess{}, errors.New("MCP login was removed during refresh")
	}
	if err != nil {
		return savedAccess{}, err
	}
	return savedAccess{c.Access, sha256.Sum256([]byte(*update))}, nil
}

func (c savedGrant) usableAccess() string {
	if c.expired() {
		return ""
	}
	return c.Access
}

var errRefreshUnavailable = errors.New("the saved login couldn't be renewed; try again shortly")

var errRefreshRefused = errors.New("MCP authorization server refused the refresh token; sign in again")

// A permanent refusal deletes a saved grant. Only an unambiguous, exact
// OAuth error field at an eligible status can authorize that change.
func refreshRefusal(status int, body []byte) string {
	if status != 200 && (status < 400 || status >= 500 || status == 429) || !json.Valid(body) {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, _ := dec.Token(); t != json.Delim('{') {
		return ""
	}
	var code string
	seen := false
	for dec.More() {
		key, _ := dec.Token()
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return ""
		}
		if key == "error" {
			if seen || json.Unmarshal(value, &code) != nil {
				return ""
			}
			seen = true
		}
	}
	switch code {
	case "invalid_grant", "invalid_client", "unauthorized_client", "invalid_refresh_token":
		return code
	}
	return ""
}

func (c *savedGrant) refresh(ctx context.Context, encoded string) (*string, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.Refresh}, "resource": {*c.Resource}}
	resp, err := postOAuthForm(ctx, c.TokenEndpoint, c.Method, *c.ClientID, c.Secret, form, 30*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("MCP token refresh request failed")
	}
	defer resp.Body.Close()
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	defer clear(body)
	if err != nil || len(body) > limit {
		return nil, errors.New("couldn't read MCP token refresh response")
	}
	var result struct {
		Access  string          `json:"access_token"`
		Type    *string         `json:"token_type"`
		Refresh *string         `json:"refresh_token"`
		Expires json.RawMessage `json:"expires_in"`
		Error   string          `json:"error"`
	}
	parsed := json.Unmarshal(body, &result) == nil
	status := resp.StatusCode
	if !parsed || result.Error != "" || status != http.StatusOK {
		if code := refreshRefusal(status, body); code != "" {
			return nil, fmt.Errorf("%w (%s)", errRefreshRefused, code)
		}
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("MCP token refresh returned HTTP %d", status)
	}
	if !parsed || result.Type == nil || slices.Contains([]string{"dpop", "pop", "mac", "n_a"}, strings.ToLower(*result.Type)) || !validAccessToken(result.Access) {
		return nil, errors.New("invalid MCP token refresh response")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(encoded), &fields); err != nil {
		return nil, err
	}
	c.Access = result.Access
	fields["access"], _ = json.Marshal(result.Access)
	if result.Refresh != nil {
		fields["refresh"], _ = json.Marshal(*result.Refresh)
	}
	fields["expires_at_ms"] = json.RawMessage("null")
	skew := int64(30000)
	var seconds *uint64
	if json.Unmarshal(result.Expires, &seconds) == nil && seconds != nil {
		ms := int64(min(*seconds, math.MaxInt32)) * 1000
		fields["expires_at_ms"], _ = json.Marshal(time.Now().UnixMilli() + ms)
		skew = min(skew, ms/2)
	}
	fields["skew_ms"], _ = json.Marshal(skew)
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	next := string(raw)
	return &next, nil
}

func validAccessToken(token string) bool {
	if token == "" {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] < 0x20 || token[i] > 0x7e {
			return false
		}
	}
	return true
}

func postOAuthForm(ctx context.Context, endpoint, method, id, secret string, form url.Values, timeout time.Duration) (*http.Response, error) {
	switch method {
	case "none":
		form.Set("client_id", id)
	case "client_secret_post":
		form.Set("client_id", id)
		form.Set("client_secret", secret)
	case "client_secret_basic":
	default:
		return nil, errors.New("unsupported OAuth client authentication method")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if method == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(secret))
	}
	client := http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return client.Do(req)
}
