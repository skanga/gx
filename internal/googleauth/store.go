package googleauth

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"gx/internal/filelock"
	"gx/internal/gateway"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const SessionFile = "google-auth.json"
const recordLimit = 256 << 10

type sessionRecord struct {
	Version  int                `json:"schema_version"`
	Active   string             `json:"active_account_sub"`
	Accounts map[string]account `json:"accounts"`
}

var errRecord = errors.New("invalid saved Google session")

func (r sessionRecord) validate() error {
	if r.Version != 1 || len(r.Accounts) == 0 || len(r.Accounts) > 16 {
		return errRecord
	}
	if _, ok := r.Accounts[r.Active]; !ok {
		return errRecord
	}
	for id, a := range r.Accounts {
		if id != a.Subject || len(id) == 0 || len(id) > 1024 || strings.IndexFunc(id, func(c rune) bool { return c < '!' || c > '~' }) >= 0 {
			return errRecord
		}
		for _, field := range []string{a.Email, a.ClientID, a.AccessToken, a.RefreshToken} {
			if !validStoredText(field) {
				return errRecord
			}
		}
		if a.DPoPNonce != "" && !validStoredText(a.DPoPNonce) {
			return errRecord
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(a.PrivateKey)
		if err != nil || len(a.PrivateKey) != 43 {
			return errRecord
		}
		_, err = ecdh.P256().NewPrivateKey(raw)
		clear(raw)
		if err != nil {
			return errRecord
		}
		if len(a.Scopes) > 32 {
			return errRecord
		}
		for _, scope := range a.Scopes {
			if len(scope) == 0 || len(scope) > 8192 || strings.IndexFunc(scope, func(c rune) bool { return c < '!' || c > '~' }) >= 0 {
				return errRecord
			}
		}
	}
	return nil
}

func validStoredText(s string) bool {
	return s != "" && len(s) <= 8192 && strings.IndexFunc(s, func(c rune) bool { return c < ' ' || c == 127 }) < 0
}

func loadRecord(path string) (sessionRecord, error) {
	var r sessionRecord
	// Allow for platform encryption overhead on disk.
	if _, err := os.Lstat(path); err != nil {
		return r, err
	}
	data, err := gateway.ReadPrivateFile(path, recordLimit+8192)
	if err != nil {
		return r, err
	}
	defer clear(data)
	if len(data) > recordLimit || json.Unmarshal(data, &r) != nil {
		return r, errRecord
	}
	return r, r.validate()
}

func saveExchange(ctx context.Context, path string, result *exchangeResult) error {
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return err
	}
	defer lock.Close()
	r, err := loadRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		r = sessionRecord{Version: 1, Accounts: make(map[string]account)}
	} else if err != nil {
		return err
	}
	a := *result.Account
	raw := result.Key.D.FillBytes(make([]byte, 32))
	a.PrivateKey = base64.RawURLEncoding.EncodeToString(raw)
	clear(raw)
	a.DPoPNonce = result.Nonce
	r.Accounts[a.Subject] = a
	r.Active = a.Subject
	return writeRecord(ctx, path, r)
}

func writeRecord(ctx context.Context, path string, r sessionRecord) error {
	if err := r.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	defer clear(data)
	if len(data) > recordLimit {
		return errRecord
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return gateway.WritePrivateFile(path, data)
}

func activeAccount() (*account, error) {
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return nil, err
	}
	r, err := loadRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a := r.Accounts[r.Active]
	return &a, nil
}

// HasSession reports whether the profile has an active Google plan login.
func HasSession() (bool, error) { a, err := activeAccount(); return a != nil, err }

// PlanToken returns the active plan credential, or an empty string for API-key profiles.
func PlanToken() (string, error) {
	a, err := activeAccount()
	if a == nil || err != nil {
		return "", err
	}
	if a.AccessExpires <= time.Now().Unix() {
		return "", errors.New("Google plan access expired. Run gx login google to sign in again.")
	}
	return a.AccessToken, nil
}

func Logout(ctx context.Context) (string, error) {
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return "", err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	r, err := loadRecord(path)
	plan := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if plan {
		delete(r.Accounts, r.Active)
		if len(r.Accounts) == 0 {
			if err = os.Remove(path); err == nil {
				err = filelock.SyncDir(filepath.Dir(path))
			}
		} else {
			r.Active = slices.Min(slices.Collect(maps.Keys(r.Accounts)))
			err = writeRecord(ctx, path, r)
		}
		if err != nil {
			return "", err
		}
	}
	key, err := gateway.GeminiLogout(ctx)
	if !plan || err != nil {
		return key, err
	}
	notice := "Signed out of Google AI Ultra plan on this device."
	if key == "Signed out of Google." {
		notice += "\n" + key
	}
	return notice, nil
}
