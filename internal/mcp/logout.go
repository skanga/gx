package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	readOnly bool
	Version  int               `json:"version"`
	Servers  []json.RawMessage `json:"servers"`
}

// A nil edit reads the current grant. A nil replacement removes it.
type credentialEdit struct {
	expected, replacement        *string
	expectAbsent, requirePresent bool
}

func storedCredential(ctx context.Context, storage, cwd string, s Server, edit *credentialEdit) (string, bool, error) {
	root, err := filepath.Abs(storage)
	if err != nil {
		return "", false, err
	}
	create := edit != nil && edit.replacement != nil && edit.expected == nil && !edit.requirePresent
	if create {
		if err := os.MkdirAll(root, 0700); err != nil {
			return "", false, err
		}
	}
	root, err = filepath.EvalSymlinks(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	dir := filepath.Join(root, "mcp-credentials")
	if create {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", false, err
		}
	}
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
	if edit != nil {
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
	doc, err := readCredentialDocument(path)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return "", false, nil
		}
		doc = credentialDocument{Version: 2, Servers: []json.RawMessage{}}
	} else if err != nil {
		return "", false, err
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
	if index < 0 && !create {
		return "", false, nil
	}
	if edit == nil {
		return credential, true, nil
	}
	if edit.expectAbsent && index >= 0 {
		return "", false, errors.New("MCP login changed during sign-in")
	}
	if edit.expected != nil && *edit.expected != credential {
		return "", false, errors.New("MCP login changed during refresh")
	}
	if doc.readOnly {
		return "", false, errors.New("MCP credentials file is read-only")
	}
	if edit.replacement == nil {
		doc.Servers = slices.Delete(doc.Servers, index, index+1)
	} else {
		if index < 0 {
			entry, err := json.Marshal(credentialEntry{Name: s.Name, URL: address, Workspace: workspace, Mod: s.Mod, Credential: edit.replacement})
			if err != nil {
				return "", false, err
			}
			doc.Servers = append(doc.Servers, entry)
		} else {
			var entry map[string]json.RawMessage
			if err := json.Unmarshal(doc.Servers[index], &entry); err != nil {
				return "", false, err
			}
			entry["credential"], err = json.Marshal(*edit.replacement)
			if err == nil {
				doc.Servers[index], err = json.Marshal(entry)
			}
			if err != nil {
				return "", false, err
			}
		}
	}
	doc.Version = 2
	raw, err := json.Marshal(doc)
	if err != nil {
		return "", false, err
	}
	defer clear(raw)
	return credential, true, writePrivateBytes(path, raw)
}

func writePrivateBytes(path string, raw []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mcp-secret-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return filelock.SyncDir(dir)
}

var badStore = errors.New("saved MCP logins are damaged or use an unsupported version")

func readCredentialDocument(path string) (credentialDocument, error) {
	var doc credentialDocument
	f, err := safepath.Open(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return doc, os.ErrNotExist
	}
	if err != nil {
		return doc, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return doc, err
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		f.Close()
		return doc, errors.New("MCP credentials file must be private")
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	err = errors.Join(err, f.Close())
	defer clear(data)
	if err != nil {
		return doc, err
	}
	if len(data) > limit || json.Unmarshal(data, &doc) != nil || doc.Servers == nil || (doc.Version != 1 && doc.Version != 2) {
		return doc, badStore
	}
	doc.readOnly = info.Mode().Perm()&0200 == 0
	return doc, nil
}

// Serialize with refresh and with sign-in's final configuration check.
func forgetRemovedLogin(ctx context.Context, storage, cwd string, s Server) (bool, error) {
	lock, err := lockLogin(ctx, storage, cwd, s)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	_, deleted, err := storedCredential(ctx, storage, cwd, s, &credentialEdit{})
	return deleted, err
}

func (r *Runtime) logout(ctx context.Context, storage, cwd string, s Server, out io.Writer) error {
	if s.Transport == "stdio" {
		return fmt.Errorf("%s runs a command, so it has no login.", safeText(s.Name))
	}
	lock, err := lockLogin(ctx, storage, cwd, s)
	if err != nil {
		return err
	}
	defer lock.Close()
	credential, found, err := storedCredential(ctx, storage, cwd, s, nil)
	if err != nil {
		return signInStoreError("sign out of", s.Name, storage, err)
	}
	if !found {
		_, err = fmt.Fprintf(out, "%s wasn't signed in.\n", safeText(s.Name))
		if err == nil {
			RetrySignOuts(ctx, storage)
		}
		return err
	}
	item := revocationFromGrant(credential, s.endpoint)
	attempted := s.Status == "not_started" && item.usable()
	var queue *revocationQueue
	var kept bool
	if attempted {
		queue, _ = openRevocations(ctx, storage)
		if queue != nil {
			defer queue.close()
			kept = queue.keep(item)
		}
	}
	if _, _, err = storedCredential(ctx, storage, cwd, s, &credentialEdit{expected: &credential}); err != nil {
		if kept {
			queue.forget(item)
		}
		return fmt.Errorf("couldn't sign out of %s: %w", safeText(s.Name), err)
	}
	r.dropServer(s.Name)
	delete(r.refreshRetries, s.Name)
	delete(r.challenges, s.Name)
	delete(r.failures, s.Name)
	r.publishCompletions("")
	confirmed := attempted && item.send(ctx)
	if confirmed && kept {
		queue.forget(item)
	}
	message := "Signed out of %s.\n"
	if !attempted {
		message = "Signed out of %s here, but the login wasn't revoked at its server, so its tokens stay valid until they expire.\n"
	} else if !confirmed && kept {
		message = "Signed out of %s here, but its server didn't confirm the revocation, so its tokens may stay valid for now. gx will try again later.\n"
	} else if !confirmed {
		message = "Signed out of %s here, but its server didn't confirm the revocation, so its tokens may stay valid until they expire.\n"
	}
	_, err = fmt.Fprintf(out, message, safeText(s.Name))
	if err == nil {
		if queue != nil {
			queue.retry(ctx, item.Token)
		} else if !attempted {
			RetrySignOuts(ctx, storage)
		}
	}
	return err
}
