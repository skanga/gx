package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

const revocationsFile = "mcp-revocations.json"

type revocation struct {
	Saved    int64  `json:"saved_at_ms"`
	Token    string `json:"refresh_token"`
	Hint     string `json:"token_type_hint"`
	Endpoint string `json:"revocation_endpoint"`
	Client   string `json:"client_id"`
	Secret   string `json:"client_secret,omitempty"`
	Method   string `json:"client_auth"`
	Server   string `json:"server_url"`
}

func revocationFromGrant(encoded, server string) revocation {
	var grant savedGrant
	if json.Unmarshal([]byte(encoded), &grant) != nil || grant.ClientID == nil || grant.Revoke == nil {
		return revocation{}
	}
	item := revocation{Saved: time.Now().UnixMilli(), Token: grant.Refresh, Hint: "refresh_token", Endpoint: *grant.Revoke, Client: *grant.ClientID, Method: grant.Method, Server: server}
	item.Secret = grant.Secret
	if item.Token == "" {
		item.Token, item.Hint = grant.Access, "access_token"
	}
	return item
}

func (v revocation) usable() bool {
	return v.Token != "" && v.Client != "" && (v.Hint == "refresh_token" || v.Hint == "access_token") &&
		slices.Contains([]string{"none", "client_secret_basic", "client_secret_post"}, v.Method) &&
		validateEndpoint(v.Server) == nil && oauthEndpointAllowed(v.Endpoint, v.Server)
}

func (v revocation) send(ctx context.Context) bool {
	resp, err := postOAuthForm(ctx, v.Endpoint, v.Method, v.Client, v.Secret, url.Values{"token": {v.Token}, "token_type_hint": {v.Hint}}, 3*time.Second)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode/100 == 2
}

type revocationQueue struct {
	path  string
	lock  *os.File
	items []revocation
}

type revocationDocument struct {
	Version int          `json:"version"`
	Entries []revocation `json:"entries"`
}

// Keep the file lock through the bounded HTTP attempts. A process exit releases
// its claim automatically and leaves unconfirmed records available for retry.
func openRevocations(ctx context.Context, storage string) (*revocationQueue, error) {
	root, err := filepath.EvalSymlinks(storage)
	if err != nil {
		return nil, err
	}
	dir, err := safepath.Open(root, true)
	if err != nil {
		return nil, err
	}
	dir.Close()
	path := filepath.Join(root, revocationsFile)
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return nil, err
	}
	q := &revocationQueue{path: path, lock: lock}
	f, err := safepath.Open(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return q, nil
	}
	if err != nil {
		q.close()
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		q.close()
		return nil, errors.New("MCP sign-out file must be private and writable")
	}
	const limit = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	defer clear(raw)
	var doc revocationDocument
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || doc.Entries == nil || len(doc.Entries) > 8 {
		q.close()
		return nil, errors.New("invalid saved MCP sign-outs")
	}
	q.items = doc.Entries
	return q, nil
}

func (q *revocationQueue) close() { q.lock.Close() }

func (q *revocationQueue) save(items []revocation) bool {
	if len(items) == 0 {
		if err := os.Remove(q.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false
		}
		if filelock.SyncDir(filepath.Dir(q.path)) != nil {
			return false
		}
	} else {
		for {
			raw, err := json.Marshal(revocationDocument{Version: 1, Entries: items})
			if err != nil {
				return false
			}
			if len(raw) <= 256<<10 {
				err = writePrivateBytes(q.path, raw)
				clear(raw)
				if err != nil {
					return false
				}
				break
			}
			clear(raw)
			if len(items) == 1 {
				return false
			}
			items = items[1:]
		}
	}
	q.items = items
	return true
}

func (q *revocationQueue) keep(v revocation) bool {
	for _, field := range []string{v.Token, v.Endpoint, v.Client, v.Secret, v.Method, v.Server} {
		if len(field) > 4096 {
			return false
		}
	}
	items := slices.DeleteFunc(slices.Clone(q.items), func(old revocation) bool { return old.Token == v.Token })
	items = append(items, v)
	return q.save(items[max(0, len(items)-8):])
}

func (q *revocationQueue) forget(v revocation) {
	q.save(slices.DeleteFunc(slices.Clone(q.items), func(old revocation) bool { return old.Token == v.Token }))
}

func RetrySignOuts(ctx context.Context, storage string) {
	if _, err := os.Lstat(filepath.Join(storage, revocationsFile)); err != nil {
		return
	}
	q, err := openRevocations(ctx, storage)
	if err != nil {
		return
	}
	defer q.close()
	q.retry(ctx, "")
}

func (q *revocationQueue) retry(ctx context.Context, skip string) {
	if len(q.items) == 0 {
		return
	}
	// A crash between queuing the revocation and deleting the login can
	// leave the token active. A subsequent sign-in may also reuse a token.
	doc, err := readCredentialDocument(filepath.Join(filepath.Dir(q.path), "mcp-credentials", "credentials-v3.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	active := map[string]bool{}
	for _, raw := range doc.Servers {
		var entry credentialEntry
		if json.Unmarshal(raw, &entry) != nil || entry.Credential == nil {
			return
		}
		var grant savedGrant
		if json.Unmarshal([]byte(*entry.Credential), &grant) == nil {
			active[grant.Access], active[grant.Refresh] = true, true
		}
	}
	failed := map[string]bool{}
	now := time.Now()
	cutoff := now.Add(-30 * 24 * time.Hour).UnixMilli()
	// Reset timestamps from a clock that moved backwards so records still expire.
	normalized := slices.Clone(q.items)
	changed := false
	for i := range normalized {
		if normalized[i].Saved > now.UnixMilli() {
			normalized[i].Saved = now.UnixMilli()
			changed = true
		}
	}
	if changed && !q.save(normalized) {
		return
	}
	for _, v := range slices.Clone(q.items) {
		if ctx.Err() != nil {
			return
		}
		if v.Token == skip {
			continue
		}
		if v.Saved < cutoff || !v.usable() || active[v.Token] {
			q.forget(v)
			continue
		}
		if failed[v.Server] {
			continue
		}
		if v.send(ctx) {
			q.forget(v)
		} else {
			failed[v.Server] = true
		}
	}
}
