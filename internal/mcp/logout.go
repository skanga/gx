package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

// The file backend uses the same versioned document as fx, in gx's profile.
type credentialEntry struct {
	Name       string  `json:"name"`
	URL        string  `json:"url"`
	Workspace  string  `json:"workspace,omitempty"`
	Mod        string  `json:"mod_name,omitempty"`
	Credential *string `json:"credential"`
}

type credentialDocument struct {
	Version int               `json:"version"`
	Servers []json.RawMessage `json:"servers"`
}

func storedCredential(ctx context.Context, storage, cwd string, s Server, remove bool) (string, bool, error) {
	root, err := filepath.Abs(storage)
	if err != nil {
		return "", false, err
	}
	root, err = filepath.EvalSymlinks(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	dir := filepath.Join(root, "mcp-credentials")
	d, err := safepath.Open(dir, true)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	info, err := d.Stat()
	d.Close()
	if err != nil {
		return "", false, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return "", false, errors.New("MCP credentials directory must be private")
	}
	if remove {
		lockPath := filepath.Join(dir, "credentials-v3.lock")
		deadline := time.Now().Add(2 * time.Second)
		for {
			lock, err := filelock.Try(lockPath)
			if err == nil {
				defer lock.Close()
				break
			}
			if !errors.Is(err, filelock.ErrBusy) || time.Now().After(deadline) {
				return "", false, err
			}
			select {
			case <-ctx.Done():
				return "", false, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	path := filepath.Join(dir, "credentials-v3.json")
	f, err := safepath.Open(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	info, err = f.Stat()
	if err != nil {
		f.Close()
		return "", false, err
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		f.Close()
		return "", false, errors.New("MCP credentials file must be private")
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	err = errors.Join(err, f.Close())
	defer clear(data)
	if err != nil {
		return "", false, err
	}
	var doc credentialDocument
	badStore := errors.New("saved MCP logins are damaged or use an unsupported version")
	if len(data) > limit || json.Unmarshal(data, &doc) != nil || doc.Servers == nil || (doc.Version != 1 && doc.Version != 2) {
		return "", false, badStore
	}
	workspace := ""
	if s.Source == "project" {
		workspace = cwd
	}
	address := s.endpoint
	if address == "" {
		address = s.target
	}
	index := -1
	var credential string
	for i, raw := range doc.Servers {
		var e credentialEntry
		if json.Unmarshal(raw, &e) != nil || e.Name == "" || e.URL == "" || e.Credential == nil {
			return "", false, badStore
		}
		if e.Name == s.Name && e.URL == address && e.Workspace == workspace && e.Mod == s.Mod {
			if index >= 0 {
				return "", false, badStore
			}
			index, credential = i, *e.Credential
		}
	}
	if index < 0 {
		return "", false, nil
	}
	if !remove {
		return credential, true, nil
	}
	doc.Servers = slices.Delete(doc.Servers, index, index+1)
	doc.Version = 2
	tmp, err := os.CreateTemp(dir, ".credentials-*")
	if err != nil {
		return "", false, err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(doc)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", false, err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return "", false, err
	}
	return credential, true, filelock.SyncDir(dir)
}

func revokeCredential(ctx context.Context, encoded, serverURL string) (attempted, confirmed bool) {
	var c struct {
		Access, Refresh, Method string
		Endpoint                string `json:"revocation_endpoint"`
		ClientID                string `json:"client_id"`
		Secret                  string `json:"client_secret"`
	}
	if json.Unmarshal([]byte(encoded), &c) != nil || !oauthEndpointAllowed(c.Endpoint, serverURL) {
		return false, false
	}
	token, hint := c.Refresh, "refresh_token"
	if token == "" {
		token, hint = c.Access, "access_token"
	}
	if token == "" {
		return false, false
	}
	form := url.Values{"token": {token}, "token_type_hint": {hint}}
	switch c.Method {
	case "none":
		form.Set("client_id", c.ClientID)
	case "client_secret_post":
		form.Set("client_id", c.ClientID)
		form.Set("client_secret", c.Secret)
	case "client_secret_basic":
	default:
		return false, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return false, false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.Method == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(c.ClientID), url.QueryEscape(c.Secret))
	}
	client := http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return true, false
	}
	resp.Body.Close()
	return true, resp.StatusCode/100 == 2
}

func (r *Runtime) logout(ctx context.Context, storage, cwd string, s Server, out io.Writer) error {
	if s.Transport == "stdio" {
		return fmt.Errorf("%s runs a command, so it has no login.", safeText(s.Name))
	}
	credential, found, err := storedCredential(ctx, storage, cwd, s, true)
	if err != nil {
		return fmt.Errorf("couldn't sign out of %s: %w", safeText(s.Name), err)
	}
	if !found {
		_, err = fmt.Fprintf(out, "%s wasn't signed in.\n", safeText(s.Name))
		return err
	}
	r.dropServer(s.Name)
	r.publishCompletions("")
	var attempted, confirmed bool
	if s.Status == "not_started" {
		attempted, confirmed = revokeCredential(ctx, credential, s.endpoint)
	}
	message := "Signed out of %s.\n"
	if !attempted {
		message = "Signed out of %s here, but the login wasn't revoked at its server, so its tokens stay valid until they expire.\n"
	} else if !confirmed {
		message = "Signed out of %s here, but its server didn't confirm the revocation, so its tokens may stay valid until they expire.\n"
	}
	_, err = fmt.Fprintf(out, message, safeText(s.Name))
	return err
}
