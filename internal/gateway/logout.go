package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"gx/internal/filelock"
	"gx/internal/profile"
	"gx/internal/safepath"
)

const RevocationsFile = "vercel-revocations.json"

type pendingRevocation struct {
	Saved   int64  `json:"saved_at"`
	Issuer  string `json:"issuer"`
	Client  string `json:"client_id"`
	Access  string `json:"access_token,omitempty"`
	Refresh string `json:"refresh_token,omitempty"`
}

func readRevocations(path string) ([]pendingRevocation, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	raw, err := ReadSessionFile(path, 256<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	var items []pendingRevocation
	if json.Unmarshal(raw, &items) != nil || len(items) > 8 {
		return nil, errors.New("invalid saved Vercel sign-outs")
	}
	return items, nil
}

func saveRevocations(path string, items []pendingRevocation) error {
	if len(items) == 0 {
		if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return filelock.SyncDir(filepath.Dir(path))
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	defer clear(raw)
	if len(raw) > 250<<10 {
		return errors.New("saved Vercel sign-outs exceed the file limit")
	}
	return WritePrivateFile(path, raw)
}

type LogoutResult struct {
	Deleted, Unconfirmed, RetryKept bool
}

// SubscriptionMessages describes the local result and any outstanding revocation.
func (r LogoutResult) SubscriptionMessages(provider string) (message, warning string) {
	message = "No " + provider + " login session found."
	if r.Deleted {
		message = "Signed out of " + provider + "."
	}
	if r.Unconfirmed {
		warning = "an earlier " + provider + " sign-out could not be confirmed"
		if r.Deleted {
			warning = "local " + provider + " session removed, but remote revocation could not be confirmed"
		}
		if r.RetryKept {
			warning += "; gx will try again later"
		}
	}
	return message, warning
}

func (r LogoutResult) Message() string {
	if r.Deleted {
		return "Signed out of Vercel."
	}
	return "No Vercel login session found."
}
func (r LogoutResult) Warning() string {
	if !r.Unconfirmed {
		return ""
	}
	if r.RetryKept {
		return "Remote Vercel sign-out could not be confirmed. gx will retry on terminal startup or a later Vercel sign-in or sign-out."
	}
	return "Remote Vercel sign-out could not be confirmed."
}

var noRevokeEndpoint = errors.New("Vercel issuer did not supply a usable revocation endpoint")

func revoke(ctx context.Context, item pendingRevocation) error {
	issuer, err := issuerURL()
	if err != nil || item.Issuer != issuer || !validKey([]byte(item.Client)) {
		return noRevokeEndpoint
	}
	m, err := discoverIssuer(ctx, issuer)
	if err != nil {
		return err
	}
	if !issuerEndpoint(issuer, m.Revoke) {
		return noRevokeEndpoint
	}
	var combined error
	for _, v := range []struct{ hint, token string }{{"refresh_token", item.Refresh}, {"access_token", item.Access}} {
		if v.token == "" {
			continue
		}
		if !validKey([]byte(v.token)) {
			return noRevokeEndpoint
		}
		form := url.Values{"client_id": {item.Client}, "token_type_hint": {v.hint}, "token": {v.token}}
		combined = errors.Join(combined, oauthJSON(ctx, m.Revoke, form, nil))
	}
	return combined
}

func (s deviceSession) revocation() pendingRevocation {
	return pendingRevocation{Saved: time.Now().Unix(), Issuer: s.Issuer, Client: s.Client, Access: s.Access, Refresh: s.Refresh}
}

func (item pendingRevocation) excluding(s deviceSession) pendingRevocation {
	if item.Refresh == s.Access || item.Refresh == s.Refresh {
		item.Refresh = ""
	}
	if item.Access == s.Access || item.Access == s.Refresh {
		item.Access = ""
	}
	return item
}

func addRevocation(items []pendingRevocation, current pendingRevocation) []pendingRevocation {
	items = slices.DeleteFunc(items, func(i pendingRevocation) bool {
		return i.Issuer == current.Issuer && i.Client == current.Client && i.Access == current.Access && i.Refresh == current.Refresh
	})
	items = append(items, current)
	return items[max(0, len(items)-8):]
}

// The caller holds the login file lock while deciding which tokens are obsolete.
func keepGrant(path string, obsolete, retained deviceSession) error {
	item := obsolete.revocation().excluding(retained)
	if item.Refresh == "" && item.Access == "" {
		return nil
	}
	queue := filepath.Join(filepath.Dir(path), RevocationsFile)
	items, err := readRevocations(queue)
	if err != nil {
		return err
	}
	return saveRevocations(queue, addRevocation(items, item))
}

func discardGrant(ctx context.Context, s deviceSession) error {
	path, err := loginPath()
	if err != nil {
		return err
	}
	// Cancelling an interactive operation still needs to persist its issued grant.
	storeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer stop()
	lock, err := filelock.ForPath(storeCtx, path)
	if err != nil {
		return err
	}
	live, loadErr := readLogin(path)
	err = keepGrant(path, s, live)
	lock.Close()
	if err != nil {
		return err
	}
	if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		return loadErr
	}
	if ctx.Err() != nil {
		return nil
	}
	return finishGrantCleanup(ctx)
}

func finishGrantCleanup(ctx context.Context) error {
	result, err := RetryVercelSignOuts(ctx)
	if err != nil {
		return err
	}
	if msg := result.Warning(); msg != "" {
		return errors.New(msg)
	}
	return nil
}

func retryRevocations(ctx context.Context, items []pendingRevocation, live deviceSession) (keep []pendingRevocation, unconfirmed bool) {
	cutoff := time.Now().Add(-30 * 24 * time.Hour).Unix()
	for idx, item := range items {
		if item.Saved < cutoff {
			continue
		}
		// A new login can receive the same tokens as an earlier grant.
		item = item.excluding(live)
		if item.Refresh == "" && item.Access == "" {
			continue
		}
		if err := revoke(ctx, item); err != nil {
			unconfirmed = true
			if !errors.Is(err, noRevokeEndpoint) {
				keep = append(keep, item)
				keep = append(keep, items[idx+1:]...)
				break
			}
		}
	}
	return
}

func VercelLogout(ctx context.Context) (LogoutResult, error) { return processSignOuts(ctx, true) }

// RetryVercelSignOuts retries retained grants while protecting credentials used by the current login.
func RetryVercelSignOuts(ctx context.Context) (LogoutResult, error) {
	return processSignOuts(ctx, false)
}

func processSignOuts(ctx context.Context, logout bool) (result LogoutResult, err error) {
	path, err := loginPath()
	if err != nil {
		return result, err
	}
	root := filepath.Dir(path)
	queuePath := filepath.Join(root, RevocationsFile)
	if _, err = os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	dir, err := safepath.Open(root, true)
	if err != nil {
		return result, err
	}
	dir.Close()
	if !logout {
		if _, err = os.Lstat(queuePath); errors.Is(err, os.ErrNotExist) {
			return result, nil
		}
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	items, queueErr := readRevocations(queuePath)
	live, loadErr := readLogin(path)
	var current pendingRevocation
	if logout && !errors.Is(loadErr, os.ErrNotExist) {
		if loadErr == nil {
			current = live.revocation()
			if queueErr == nil {
				items = addRevocation(items, current)
				queueErr = saveRevocations(queuePath, items)
			}
		}
		if info, err := os.Lstat(path); err != nil {
			return result, err
		} else if info.IsDir() {
			return result, errors.New("Vercel login path is a directory")
		}
		if err = os.Remove(path); err != nil {
			return result, err
		}
		result.Deleted = true
		if err = filelock.SyncDir(root); err != nil {
			return result, err
		}
		live = deviceSession{}
		result.Unconfirmed = loadErr != nil
	} else if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		return result, loadErr
	}
	if logout {
		if _, err := profile.SetGatewayCredentialSource(root, ""); err != nil {
			return result, err
		}
	}
	if queueErr != nil {
		if current.Access != "" {
			result.Unconfirmed = revoke(ctx, current) != nil
		}
		return result, queueErr
	}
	if len(items) == 0 {
		return result, nil
	}
	// Bound the total time spent retrying older entries on this invocation.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if current.Access != "" && len(items) > 1 {
		// Handle this logout before retrying earlier sign-outs.
		copy(items[1:], items[:len(items)-1])
		items[0] = current
	}
	keep, failed := retryRevocations(ctx, items, live)
	slices.SortStableFunc(keep, func(a, b pendingRevocation) int { return cmp.Compare(a.Saved, b.Saved) })
	result.Unconfirmed = result.Unconfirmed || failed
	if err := saveRevocations(queuePath, keep); err != nil {
		return result, err
	}
	result.RetryKept = len(keep) > 0
	return result, nil
}
