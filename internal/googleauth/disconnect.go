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
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/gateway"
)

const RevocationsFile = "google-revocations.json"
const revokeEndpoint = "https://oauth2.googleapis.com/revoke"

func enqueueRevocation(path, token string) ([]gateway.PendingToken, error) {
	if !validStoredText(token) {
		return nil, errInvalidResponse
	}
	return gateway.KeepPendingToken(path, token)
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
			cleanupErr = gateway.SavePendingTokens(queue, items[:len(items)-1])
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
	items, err := gateway.LoadPendingTokens(queue)
	if err != nil || len(items) == 0 {
		return err
	}
	r, err := loadRecord(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	remoteErr, storageErr := gateway.RetryPendingTokens(ctx, queue, items, func(token string) bool { return includesToken(r, token) }, func(ctx context.Context, token string) error { return revoke(ctx, c, token) })
	return errors.Join(remoteErr, storageErr)
}
