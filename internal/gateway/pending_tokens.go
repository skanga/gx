package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gx/internal/filelock"
)

const pendingRecordLimit = 256 << 10

func validPendingToken(s string) bool {
	return s != "" && len(s) <= 8192 && strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

type PendingToken struct {
	Token string `json:"refresh_token"`
	Saved int64  `json:"saved_at_ms"`
}
type pendingTokens struct {
	Version int            `json:"version"`
	Entries []PendingToken `json:"entries"`
}

func LoadPendingTokens(path string) ([]PendingToken, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	raw, err := ReadSessionFile(path, pendingRecordLimit+8192)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	var q pendingTokens
	if len(raw) > pendingRecordLimit || json.Unmarshal(raw, &q) != nil || q.Version != 1 || len(q.Entries) > 8 {
		return nil, errors.New("invalid pending revocation record")
	}
	for _, item := range q.Entries {
		if !validPendingToken(item.Token) {
			return nil, errors.New("invalid pending token")
		}
	}
	return q.Entries, nil
}
func SavePendingTokens(path string, items []PendingToken) error {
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
	if len(raw) > pendingRecordLimit {
		return errors.New("pending revocations exceed the file limit")
	}
	return WritePrivateFile(path, raw)
}

// KeepPendingToken is called under the session lock so sign-in and disconnect
// cannot overwrite each other's pending tokens.
func KeepPendingToken(queue, token string) ([]PendingToken, error) {
	if !validPendingToken(token) {
		return nil, errors.New("invalid pending token")
	}
	items, err := LoadPendingTokens(queue)
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(i PendingToken) bool { return i.Token == token })
	items = append(items, PendingToken{Token: token, Saved: time.Now().UnixMilli()})
	items = items[max(0, len(items)-8):]
	return items, SavePendingTokens(queue, items)
}

// RetryPendingTokens runs under the caller's session lock. A failed request
// retains that token and the rest of the queue for the next attempt.
func RetryPendingTokens(ctx context.Context, path string, items []PendingToken, active func(string) bool, revoke func(context.Context, string) error) (remoteErr, storageErr error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	now := time.Now()
	for len(items) > 0 {
		item := &items[0]
		item.Saved = min(item.Saved, now.UnixMilli())
		if item.Saved >= now.Add(-30*24*time.Hour).UnixMilli() && !active(item.Token) {
			if err := revoke(ctx, item.Token); err != nil {
				return err, SavePendingTokens(path, items)
			}
		}
		items = items[1:]
		if err := SavePendingTokens(path, items); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// ProcessSubscriptionSignOut removes the local login and retries queued grants.
// The caller holds the credential file lock through the operation. A missing
// credential is reported in loadErr as os.ErrNotExist.
func ProcessSubscriptionSignOut(ctx context.Context, path, queue string, logout bool, access, refresh string, loadErr error, revoke func(context.Context, string) error) (r LogoutResult, err error) {
	if logout && !errors.Is(loadErr, os.ErrNotExist) {
		info, err := os.Lstat(path)
		if err != nil {
			return r, err
		}
		if info.IsDir() {
			return r, errors.New("login path is a directory")
		}
		var items []PendingToken
		var kept bool
		if loadErr == nil {
			items, err = KeepPendingToken(queue, refresh)
			kept = err == nil
		}
		if err := os.Remove(path); err != nil {
			if kept {
				err = errors.Join(err, SavePendingTokens(queue, items[:len(items)-1]))
			}
			return r, err
		}
		r.Deleted = true
		if err := filelock.SyncDir(filepath.Dir(path)); err != nil {
			return r, err
		}
		r.Unconfirmed = loadErr != nil
		if loadErr == nil {
			if err := revoke(ctx, refresh); err != nil {
				r.Unconfirmed = true
				r.RetryKept = kept
				return r, nil
			}
			if kept {
				if err := SavePendingTokens(queue, items[:len(items)-1]); err != nil {
					return r, err
				}
			}
		}
		refresh, access = "", ""
	} else if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		return r, loadErr
	}
	items, err := LoadPendingTokens(queue)
	if err != nil {
		return r, err
	}
	remoteErr, storageErr := RetryPendingTokens(ctx, queue, items, func(token string) bool { return token == refresh || token == access }, revoke)
	if remoteErr != nil {
		r.Unconfirmed = true
		r.RetryKept = true
	}
	return r, storageErr
}
