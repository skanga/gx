package googleauth

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"gx/internal/filelock"
	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/safepath"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const SessionFile = "google-auth.json"
const recordLimit = 256 << 10

type sessionRecord struct {
	Version  int                `json:"schema_version"`
	Active   string             `json:"active_account_sub"`
	Accounts map[string]account `json:"accounts"`
}

var ErrDamagedSession = errors.New("Your saved Google sign-in is damaged. Run gx login google to sign in again.")

func (r sessionRecord) validate() error {
	if r.Version != 1 || len(r.Accounts) == 0 || len(r.Accounts) > 16 {
		return ErrDamagedSession
	}
	if _, ok := r.Accounts[r.Active]; !ok {
		return ErrDamagedSession
	}
	for id, a := range r.Accounts {
		if id != a.Subject || len(id) == 0 || len(id) > 1024 || strings.IndexFunc(id, func(c rune) bool { return c < '!' || c > '~' }) >= 0 {
			return ErrDamagedSession
		}
		for _, field := range []string{a.Email, a.ClientID, a.AccessToken, a.RefreshToken} {
			if !validStoredText(field) {
				return ErrDamagedSession
			}
		}
		if a.DPoPNonce != "" && !validStoredText(a.DPoPNonce) {
			return ErrDamagedSession
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(a.PrivateKey)
		if err != nil || len(a.PrivateKey) != 43 {
			return ErrDamagedSession
		}
		_, err = ecdh.P256().NewPrivateKey(raw)
		clear(raw)
		if err != nil {
			return ErrDamagedSession
		}
		if len(a.Scopes) > 32 {
			return ErrDamagedSession
		}
		for _, scope := range a.Scopes {
			if len(scope) == 0 || len(scope) > 8192 || strings.IndexFunc(scope, func(c rune) bool { return c < '!' || c > '~' }) >= 0 {
				return ErrDamagedSession
			}
		}
	}
	return nil
}

func validStoredText(s string) bool {
	return s != "" && len(s) <= 8192 && strings.IndexFunc(s, func(c rune) bool { return c < ' ' || c == 127 }) < 0
}

// Check the same directory and file constraints used when saving, before the
// browser can issue a grant. A first login may need to create the profile.
func checkSignInStorage(ctx context.Context, path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		f, err := safepath.Open(dir, true)
		if errors.Is(err, os.ErrNotExist) && dir != filepath.Dir(dir) {
			continue
		}
		if err != nil {
			return err
		}
		info, err := f.Stat()
		f.Close()
		if err != nil {
			return err
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0300 != 0300 {
			return errors.New("profile directory requires owner write and search permissions")
		}
		break
	}
	if sessionInKeychain(path) {
		_, err := keychainPresence(ctx, path)
		return err
	}
	f, err := safepath.OpenSessionFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0200 == 0 {
		return errors.New("Google session file is read-only")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		return errors.New("Google session file requires permissions 0600")
	}
	return nil
}

func loadRecord(path string) (sessionRecord, error) {
	var r sessionRecord
	var data []byte
	var err error
	if sessionInKeychain(path) {
		data, err = keychainRecord(context.Background(), path, "read", nil)
	} else {
		if _, err := os.Lstat(path); err != nil {
			return r, err
		}
		data, err = gateway.ReadSessionFile(path, recordLimit+8192)
	}
	if err != nil {
		return r, err
	}
	defer clear(data)
	if len(data) > recordLimit || !utf8.Valid(data) || json.Unmarshal(data, &r) != nil {
		return r, ErrDamagedSession
	}
	return r, r.validate()
}

func saveExchange(ctx context.Context, path string, result *exchangeResult) error {
	// A grant already exists at Google. Finish recording its disposition even
	// when the caller cancelled while the exchange response was arriving.
	lock, err := filelock.ForPath(ctx, path)
	if err != nil && ctx.Err() != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		lock, err = filelock.ForPath(cleanup, path)
	}
	if err != nil {
		return errors.Join(ctx.Err(), err)
	}
	defer lock.Close()
	err = storeAccount(ctx, path, result)
	if err == nil {
		return nil
	}
	queue := filepath.Join(filepath.Dir(path), RevocationsFile)
	_, queueErr := enqueueRevocation(queue, result.Account.RefreshToken)
	return errors.Join(err, queueErr)
}

func storeAccount(ctx context.Context, path string, result *exchangeResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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
		return ErrDamagedSession
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if sessionInKeychain(path) {
		return writeKeychainRecord(ctx, path, data)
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

// ConnectedEmail is the terminal-safe label for the active saved plan.
func ConnectedEmail() (string, error) {
	a, err := activeAccount()
	if a == nil || err != nil {
		return "", err
	}
	return displayEmail(a.Email), nil
}

// HasSession checks storage metadata. Only a caller that needs the account
// opens the credential payload or asks the OS to decrypt it.
func HasSession() (bool, error) {
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return false, err
	}
	if sessionInKeychain(path) {
		return keychainPresence(context.Background(), path)
	}
	f, err := safepath.OpenSessionFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	limit := int64(recordLimit)
	if runtime.GOOS == "windows" {
		limit += 8192 // Allow for the DPAPI envelope.
	} else if info.Mode().Perm()&0077 != 0 {
		return false, errors.New("insecure Google session file permissions")
	}
	if info.Size() == 0 || info.Size() > limit {
		return false, ErrDamagedSession
	}
	return true, nil
}

// UsePlan resolves the profile's Google credential preference without refreshing it.
func UsePlan(source string) (bool, error) {
	if source == "" {
		path, err := gateway.ProfileKeyPath(SessionFile)
		if err != nil {
			return false, err
		}
		source, err = profile.SavedCredentialSource(filepath.Dir(path))
		if err != nil {
			return false, err
		}
	}
	if source == profile.GeminiAPIKey {
		return false, nil
	}
	has, err := HasSession()
	if err == nil && !has && source == profile.GoogleSubscription {
		return false, errors.New("selected Google AI Ultra plan is unavailable; run gx login google")
	}
	return has, err
}

// PlanStatus validates a selected file-backed session for the status report.
// Keychain presence can be checked without unlocking the credential.
func PlanStatus(source string) (bool, error) {
	selected, err := UsePlan(source)
	if err != nil || !selected {
		return selected, err
	}
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return false, err
	}
	if sessionInKeychain(path) {
		return true, nil
	}
	_, err = loadRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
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
		err = removeActive(ctx, path, r)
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

func removeActive(ctx context.Context, path string, r sessionRecord) error {
	delete(r.Accounts, r.Active)
	if len(r.Accounts) == 0 {
		if sessionInKeychain(path) {
			_, err := keychainRecord(ctx, path, "delete", nil)
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		return filelock.SyncDir(filepath.Dir(path))
	}
	r.Active = slices.Min(slices.Collect(maps.Keys(r.Accounts)))
	return writeRecord(ctx, path, r)
}
