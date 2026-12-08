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
