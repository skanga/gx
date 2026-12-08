package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

const grokClientID = "b1a00492-073a-47ea-816f-4c329264a828"

type grokSession struct {
	Version int    `json:"version"`
	Token   string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Account string `json:"account_id"`
	Expires *int64 `json:"expires_at_ms"`
}

func readGrokSession(path string) (grokSession, error) {
	raw, err := ReadSessionFile(path, (64<<10)+8192)
	if err != nil {
		return grokSession{}, err
	}
	defer clear(raw)
	var s grokSession
	if len(raw) > 64<<10 || json.Unmarshal(raw, &s) != nil || s.Version != 1 || s.Expires == nil || !validPendingToken(s.Refresh) || !validKey([]byte(s.Token)) || len(s.Account) > 1024 || !validKey([]byte(s.Account)) {
		return grokSession{}, errors.New("invalid saved Grok login")
	}
	return s, nil
}

func revokeGrok(ctx context.Context, token string) error {
	return oauthJSON(ctx, "https://auth.x.ai/oauth2/revoke", url.Values{"client_id": {grokClientID}, "token": {token}}, nil)
}

func GrokLogout(ctx context.Context) (LogoutResult, error) { return grokSignOut(ctx, true) }
func RetryGrokSignOuts(ctx context.Context) error          { _, err := grokSignOut(ctx, false); return err }

func grokSignOut(ctx context.Context, logout bool) (r LogoutResult, err error) {
	path, err := ProfileKeyPath("grok-auth.json")
	if err != nil {
		return r, err
	}
	root := filepath.Dir(path)
	queue := filepath.Join(root, "grok-revocations.json")
	if !logout {
		if _, err := os.Lstat(queue); errors.Is(err, os.ErrNotExist) {
			return r, nil
		} else if err != nil {
			return r, err
		}
	}
	dir, err := safepath.Open(root, true)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	dir.Close()
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return r, err
	}
	defer lock.Close()
	live, loadErr := readGrokSession(path)
	if logout && !errors.Is(loadErr, os.ErrNotExist) {
		info, err := os.Lstat(path)
		if err != nil {
			return r, err
		}
		if info.IsDir() {
			return r, errors.New("Grok login path is a directory")
		}
		var items []PendingToken
		var kept bool
		if loadErr == nil {
			items, err = KeepPendingToken(queue, live.Refresh)
			kept = err == nil
		}
		if err := os.Remove(path); err != nil {
			if kept {
				err = errors.Join(err, SavePendingTokens(queue, items[:len(items)-1]))
			}
			return r, err
		}
		r.Deleted = true
		if err := filelock.SyncDir(root); err != nil {
			return r, err
		}
		r.Unconfirmed = loadErr != nil
		if loadErr == nil {
			if err := revokeGrok(ctx, live.Refresh); err != nil {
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
		live = grokSession{}
	} else if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		return r, loadErr
	}
	items, err := LoadPendingTokens(queue)
	if err != nil {
		return r, err
	}
	remoteErr, storageErr := RetryPendingTokens(ctx, queue, items, func(token string) bool { return token == live.Refresh || token == live.Token }, revokeGrok)
	if remoteErr != nil {
		r.Unconfirmed = true
		r.RetryKept = true
	}
	return r, storageErr
}
