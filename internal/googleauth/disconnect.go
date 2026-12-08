package googleauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/gateway"
)

const RevocationsFile = "google-revocations.json"
const revokeEndpoint = "https://oauth2.googleapis.com/revoke"

type pendingToken struct {
	Token string `json:"refresh_token"`
	Saved int64  `json:"saved_at_ms"`
}
type pendingTokens struct {
	Version int            `json:"version"`
	Entries []pendingToken `json:"entries"`
}

func loadPending(path string) ([]pendingToken, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	raw, err := gateway.ReadSessionFile(path, recordLimit+8192)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	var q pendingTokens
	if len(raw) > recordLimit || json.Unmarshal(raw, &q) != nil || q.Version != 1 || len(q.Entries) > 8 {
		return nil, errors.New("invalid saved Google disconnects")
	}
	for _, item := range q.Entries {
		if !validStoredText(item.Token) {
			return nil, errors.New("invalid saved Google disconnect")
		}
	}
	return q.Entries, nil
}
func savePending(path string, items []pendingToken) error {
	if len(items) == 0 {
		if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return filelock.SyncDir(filepath.Dir(path))
	}
	raw, err := json.Marshal(pendingTokens{Version: 1, Entries: items})
	if err != nil {
		return err
	}
	defer clear(raw)
	if len(raw) > recordLimit {
		return errors.New("saved Google disconnects exceed the file limit")
	}
	return gateway.WritePrivateFile(path, raw)
}

// enqueueRevocation is called under the session lock so sign-in and disconnect
// cannot overwrite each other's pending tokens.
func enqueueRevocation(queue, token string) ([]pendingToken, error) {
	if !validStoredText(token) {
		return nil, errInvalidResponse
	}
	items, err := loadPending(queue)
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(i pendingToken) bool { return i.Token == token })
	items = append(items, pendingToken{Token: token, Saved: time.Now().UnixMilli()})
	items = items[max(0, len(items)-8):]
	return items, savePending(queue, items)
}

func revoke(ctx context.Context, client *http.Client, token string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	form := url.Values{"token": {token}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, revokeEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	if resp.StatusCode == 400 {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
		defer clear(body)
		var result struct{ Error string }
		if err == nil && len(body) <= 8192 && json.Unmarshal(body, &result) == nil && result.Error == "invalid_token" {
			return nil
		}
	}
	return errors.New("Google revocation was not confirmed")
}

func Disconnect(ctx context.Context) (string, string, error) {
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return "", "", err
	}
	notice, warning, err := disconnect(ctx, path, http.DefaultClient)
	if err == nil && warning == "" {
		_ = retryDisconnect(ctx, path, http.DefaultClient)
	}
	return notice, warning, err
}

func includesToken(r sessionRecord, token string) bool {
	for _, a := range r.Accounts {
		if a.RefreshToken == token {
			return true
		}
	}
	return false
}

func disconnect(ctx context.Context, path string, c *http.Client) (string, string, error) {
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return "", "", err
	}
	defer lock.Close()
	r, err := loadRecord(path)
	plan := err == nil
	if !plan && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	var notice, warning string
	var cleanupErr error
	if plan {
		token := r.Accounts[r.Active].RefreshToken
		queue := filepath.Join(filepath.Dir(path), RevocationsFile)
		items, queueErr := enqueueRevocation(queue, token)
		if err := removeActive(ctx, path, r); err != nil {
			return "", "", err
		}
		// removeActive deletes the selected subject from r.Accounts. A different
		// saved account may still use the same token.
		if includesToken(r, token) {
			notice = "Signed out of Google AI Ultra plan on this device."
		} else if err := revoke(ctx, c, token); err != nil {
			warning = "Local Google session removed, but remote revocation could not be confirmed."
			if queueErr == nil {
				warning += " gx will retry later."
			}
			warning += " You can also remove gx at https://myaccount.google.com/connections."
		} else {
			notice = "Disconnected your Google Account."
		}
		if queueErr == nil && warning == "" {
			cleanupErr = savePending(queue, items[:len(items)-1])
		}
	}
	if plan {
		ctx = context.WithoutCancel(ctx)
	}
	key, err := gateway.GeminiLogout(ctx)
	if key == "Signed out of Google." {
		notice = strings.TrimSpace(key + "\n" + notice)
	} else if !plan && err == nil {
		notice = "No Google Account session found."
	}
	return notice, warning, errors.Join(err, cleanupErr)
}

func RetryDisconnect(ctx context.Context) error {
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return err
	}
	return retryDisconnect(ctx, path, http.DefaultClient)
}

func retryDisconnect(ctx context.Context, path string, c *http.Client) error {
	queue := filepath.Join(filepath.Dir(path), RevocationsFile)
	if _, err := os.Lstat(queue); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return err
	}
	defer lock.Close()
	items, err := loadPending(queue)
	if err != nil || len(items) == 0 {
		return err
	}
	r, err := loadRecord(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	now := time.Now()
	for len(items) > 0 {
		item := &items[0]
		item.Saved = min(item.Saved, now.UnixMilli())
		if item.Saved >= now.Add(-30*24*time.Hour).UnixMilli() && !includesToken(r, item.Token) {
			if err := revoke(ctx, c, item.Token); err != nil {
				return errors.Join(err, savePending(queue, items))
			}
		}
		items = items[1:]
		if err := savePending(queue, items); err != nil {
			return err
		}
	}
	return nil
}
