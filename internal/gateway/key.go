package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/profile"
	"gx/internal/safepath"
)

const KeyFile = "api-key"
const GeminiKeyFile = "gemini-api-key"
const MaxKeyBytes = 8192

func keyPath() (string, error) { return ProfileKeyPath(KeyFile) }

func ProfileKeyPath(filename string) (string, error) {
	root := os.Getenv("GX_HOME")
	if root == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(dir, "gx")
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("credential profile must be an absolute path")
	}
	return filepath.Join(root, filename), nil
}

// KeychainDisabled reports the profile key storage override from the environment.
func KeychainDisabled() bool {
	v := os.Getenv("GX_DISABLE_KEYCHAIN")
	return v == "1" || strings.EqualFold(v, "true")
}

type RequestAuth struct {
	Key, Source, Team string
	loginID           string
	teamSlug          string
	refreshable       bool
	expires           int64
}

// DisplayTeam prefers the login's readable slug. Requests and credential
// fingerprints always use the team ID.
func (a RequestAuth) DisplayTeam() string {
	if teamIdentifier.MatchString(a.teamSlug) {
		return a.teamSlug
	}
	if teamIdentifier.MatchString(a.Team) {
		return a.Team
	}
	return ""
}

func (a RequestAuth) Fingerprint() [sha256.Size]byte {
	if a.Team == "" {
		return sha256.Sum256([]byte(a.Key))
	}
	return sha256.Sum256([]byte(a.Key + "\x00" + a.Team))
}

// StoredReplacement finds a rotated token for the same saved login and team.
func (a RequestAuth) StoredReplacement() (RequestAuth, bool) {
	if a.loginID == "" {
		return RequestAuth{}, false
	}
	next := LocalRequestAuth()
	return next, next.loginID == a.loginID && next.Team == a.Team && next.Key != "" && next.Key != a.Key
}

// RenewRejectedLogin reloads the selected team and token as a pair. Other
// credential sources do not participate in saved-login recovery.
func (a RequestAuth) RenewRejectedLogin(ctx context.Context) (RequestAuth, bool) {
	current := LocalRequestAuth()
	if a.Source != "Vercel login" || current.Source != a.Source {
		return RequestAuth{}, false
	}
	if current.Fingerprint() != a.Fingerprint() {
		return current, true
	}
	if _, ok, err := reloadLogin(ctx, true, &a); err != nil || !ok {
		return RequestAuth{}, false
	}
	next := LocalRequestAuth()
	return next, next.Source == a.Source && next.Key != ""
}

// StoredLoginChanged checks only the login file while an interactive turn
// waits. An absent login must not trigger repeated keychain lookups.
func StoredLoginChanged(ctx context.Context, previous string) bool {
	source, err := gatewayPreference()
	if err != nil || source != "" && source != "fx_login" {
		return false
	}
	s, ok, err := savedLoginCredential(ctx, false)
	if err != nil || !ok || source == "" && !s.Preferred && (os.Getenv("VERCEL_OIDC_TOKEN") != "" || os.Getenv("AI_GATEWAY_API_KEY") != "") {
		return false
	}
	return fmt.Sprintf("%x", (RequestAuth{Key: s.Access, Team: s.TeamID}).Fingerprint()) != previous
}

func LocalRequestAuth() RequestAuth {
	auth, _ := resolveCredential(context.Background(), false)
	return auth
}
func RequestCredential(ctx context.Context) (RequestAuth, error) { return resolveCredential(ctx, true) }

type CredentialStatus struct {
	Source, Team         string
	Refreshable, Expired bool
}

// LocalCredentialStatus resolves the source and display team together without
// refreshing the login or returning its secret.
func LocalCredentialStatus() (CredentialStatus, error) {
	auth, err := resolveCredential(context.Background(), false)
	return CredentialStatus{Source: auth.Source, Team: auth.DisplayTeam(), Refreshable: auth.refreshable, Expired: auth.expires > 0 && time.Now().Unix() >= auth.expires}, err
}

func LocalCredential() (key, source string, err error) {
	auth, err := resolveCredential(context.Background(), false)
	return auth.Key, auth.Source, err
}
func gatewayPreference() (string, error) {
	// Stateless editor sessions can authenticate with the environment alone.
	if os.Getenv("GX_HOME") == "" {
		if dir, err := os.UserConfigDir(); err != nil || !filepath.IsAbs(dir) {
			return "", nil
		}
	}
	path, err := keyPath()
	if err != nil {
		return "", err
	}
	source, err := profile.SavedCredentialSource(filepath.Dir(path))
	if profile.IsGatewayCredentialSource(source) {
		return source, err
	}
	return "", err
}

func resolveCredential(ctx context.Context, refresh bool) (RequestAuth, error) {
	preferred, err := gatewayPreference()
	if err != nil {
		return RequestAuth{Source: "unavailable"}, err
	}
	return resolveSource(ctx, refresh, preferred)
}

func resolveSource(ctx context.Context, refresh bool, preferred string) (RequestAuth, error) {
	return lookupSource(ctx, refresh, preferred, storedKey)
}

func lookupSource(ctx context.Context, refresh bool, preferred string, readStored func(context.Context) (string, string, error)) (RequestAuth, error) {
	missing := RequestAuth{Source: "missing"}
	for _, env := range []struct{ source, name, label string }{
		{"vercel_oidc_token", "VERCEL_OIDC_TOKEN", "Vercel OIDC"},
		{"ai_gateway_api_key", "AI_GATEWAY_API_KEY", "API key"},
	} {
		if preferred != "" && preferred != env.source {
			continue
		}
		if key := os.Getenv(env.name); key != "" {
			if preferred == "" {
				// Older profiles record an explicit team choice on the login itself.
				if s, ok, _ := savedLoginCredential(ctx, false); ok && s.Preferred {
					break
				}
			}
			return RequestAuth{Key: key, Source: env.label}, nil
		}
		if preferred == env.source {
			return missing, nil
		}
	}
	var loginErr error
	if preferred != "stored_key" {
		s, ok, err := savedLoginCredential(ctx, refresh)
		if err == nil && ok {
			return RequestAuth{Key: s.Access, Source: "Vercel login", Team: s.TeamID, loginID: s.ID, teamSlug: s.TeamSlug, refreshable: s.Refresh != "", expires: s.Expires}, nil
		}
		loginErr = err
		if preferred == "fx_login" {
			if err != nil {
				return RequestAuth{Source: "unavailable"}, err
			}
			return missing, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return RequestAuth{Source: "unavailable"}, err
	}
	key, source, err := readStored(ctx)
	if source == "missing" && err == nil && loginErr != nil {
		return RequestAuth{Source: "unavailable"}, loginErr
	}
	return RequestAuth{Key: key, Source: source}, err
}

func storedKey(ctx context.Context) (key, source string, err error) {
	return readProfileKey(ctx, KeyFile)
}

func readProfileKey(ctx context.Context, filename string) (key, source string, err error) {
	if filename == KeyFile && KeychainDisabled() {
		return "", "missing", nil
	}
	path, err := ProfileKeyPath(filename)
	if err != nil {
		return "", "unavailable", err
	}
	var raw []byte
	if useKeychain(filename) {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		raw, err = exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", keyService(path), "-a", "gx", "-w").Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 44 {
			return "", "missing", nil
		}
	} else {
		raw, err = readStoredKey(path)
		if errors.Is(err, os.ErrNotExist) {
			return "", "missing", nil
		}
	}
	if err != nil {
		return "", "unavailable", fmt.Errorf("could not read the stored %s API key", keyProvider(filename))
	}
	defer clear(raw)
	if filename == GeminiKeyFile {
		if !useKeychain(filename) && len(raw) > MaxKeyBytes {
			return "", "unavailable", errors.New("stored Gemini API key exceeds the size limit")
		}
		key = string(bytes.Trim(raw, " \t\r\n"))
	} else {
		key = strings.Trim(string(raw), "\r\n")
	}
	if key == "" {
		return "", "missing", nil
	}
	if !validProfileKey(filename, []byte(key)) {
		return "", "unavailable", fmt.Errorf("invalid stored %s API key", keyProvider(filename))
	}
	return key, "stored API key", nil
}

func keyProvider(filename string) string {
	if filename == GeminiKeyFile {
		return "Gemini"
	}
	return "Gateway"
}

// KeyStorageLabel describes where the interactive key prompt will save a key.
func KeyStorageLabel(filename string) string {
	if useKeychain(filename) {
		return "macOS Keychain"
	}
	return "profile file"
}

func useKeychain(filename string) bool {
	return runtime.GOOS == "darwin" && !(filename == GeminiKeyFile && KeychainDisabled())
}
func keyService(path string) string {
	return fmt.Sprintf("gx.%s.%x", strings.ToLower(keyProvider(filepath.Base(path))), sha256.Sum256([]byte(path)))
}
func GeminiCredential(ctx context.Context, envKey string) (key, source string, err error) {
	if envKey != "" {
		return envKey, "API key", nil
	}
	return readProfileKey(ctx, GeminiKeyFile)
}

// GeminiKeyStatus checks Keychain metadata without asking to unlock the secret.
func GeminiKeyStatus(ctx context.Context) (string, error) {
	return storedKeyStatus(ctx, GeminiKeyFile)
}

// GatewayKeyOptions lists the available origins without prompting for a Keychain secret.
func GatewayKeyOptions(ctx context.Context) (options []string, active string, err error) {
	if os.Getenv("AI_GATEWAY_API_KEY") != "" {
		options = append(options, "env")
	}
	status := "missing"
	if !KeychainDisabled() {
		status, err = storedKeyStatus(ctx, KeyFile)
		if status == "stored API key" {
			options = append(options, "saved")
		}
		options = append(options, "new")
	}
	preferred, prefErr := gatewayPreference()
	if prefErr != nil {
		return options, "", errors.Join(err, prefErr)
	}
	// The inventory already checked the stored key. Reuse its status while
	// applying normal precedence, including team choices from older profiles.
	auth, _ := lookupSource(ctx, false, preferred, func(context.Context) (string, string, error) { return "", status, err })
	switch auth.Source {
	case "API key":
		active = "env"
	case "stored API key":
		active = "saved"
	}
	return options, active, err
}

func storedKeyStatus(ctx context.Context, filename string) (string, error) {
	if !useKeychain(filename) {
		_, source, err := readProfileKey(ctx, filename)
		return source, err
	}
	path, err := ProfileKeyPath(filename)
	if err != nil {
		return "unavailable", err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err = exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", keyService(path), "-a", "gx").Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 44 {
		return "missing", nil
	}
	if err != nil {
		return "unavailable", fmt.Errorf("could not check the stored %s API key", keyProvider(filename))
	}
	return "stored API key", nil
}

func GeminiLogout(ctx context.Context) (string, error) {
	deleted, err := deleteGeminiKey(ctx)
	if err != nil {
		return "", err
	}
	if deleted {
		return "Signed out of Google.", nil
	}
	return "No Google API key found.", nil
}

func deleteGeminiKey(ctx context.Context) (bool, error) {
	path, err := ProfileKeyPath(GeminiKeyFile)
	if err != nil {
		return false, err
	}
	if useKeychain(GeminiKeyFile) {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		err = exec.CommandContext(ctx, "/usr/bin/security", "delete-generic-password", "-s", keyService(path), "-a", "gx").Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 44 {
			return false, nil
		}
		return err == nil, err
	}
	dir, err := safepath.Open(filepath.Dir(path), true)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer dir.Close()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("invalid Gemini API key file")
	}
	if err = os.Remove(path); err != nil {
		return false, err
	}
	return true, filelock.SyncDir(filepath.Dir(path))
}

func readStoredKey(path string) ([]byte, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	return ReadPrivateFile(path, 2*MaxKeyBytes)
}

func ReadPrivateFile(path string, limit int64) ([]byte, error) {
	f, err := safepath.Open(path, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readPrivateHandle(f, limit)
}

// ReadSessionFile also checks that the opened credential record has a single live link.
func ReadSessionFile(path string, limit int64) ([]byte, error) {
	f, err := safepath.OpenSessionFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readPrivateHandle(f, limit)
}

func readPrivateHandle(f *os.File, limit int64) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("insecure key file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("invalid key file")
	}
	return decodeKey(data)
}

func validKey(key []byte) bool { return printableKey(key, 0x21) }

func printableKey(key []byte, minimum byte) bool {
	if len(key) == 0 || len(key) > MaxKeyBytes {
		return false
	}
	for _, b := range key {
		if b < minimum || b > 0x7e {
			return false
		}
	}
	return true
}

func validProfileKey(filename string, key []byte) bool {
	if filename == GeminiKeyFile {
		return len(key) > 0 && len(key) <= MaxKeyBytes
	}
	return printableKey(key, 0x20)
}

// StoreKey delegates masked input to the native Keychain on macOS.
func StoreKey(ctx context.Context, prompt func() ([]byte, error)) (string, error) {
	return storeProfileKey(ctx, KeyFile, prompt)
}
func StoreGeminiKey(ctx context.Context, prompt func() ([]byte, error)) (string, error) {
	return storeProfileKey(ctx, GeminiKeyFile, prompt)
}

// SaveGeminiKey stores a key supplied by the terminal's hidden input field.
func SaveGeminiKey(ctx context.Context, key []byte) error {
	key = bytes.Trim(key, " \t\r\n")
	if !validProfileKey(GeminiKeyFile, key) {
		return errors.New("invalid Gemini API key")
	}
	return saveInputKey(ctx, GeminiKeyFile, key)
}

// SaveGatewayKey checks the new credential before replacing a previously saved key.
func SaveGatewayKey(ctx context.Context, key []byte) error {
	if KeychainDisabled() {
		return errors.New("stored API keys are disabled by GX_DISABLE_KEYCHAIN")
	}
	if !validKey(key) {
		return errors.New("invalid Gateway API key")
	}
	origin, err := Origin()
	if err != nil {
		return err
	}
	resp, err := catalogResponse(ctx, origin, string(key), "")
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 32<<10))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return CatalogError("AuthenticationRejected")
	default:
		return CatalogError("GatewayUnavailable")
	}
	return saveInputKey(ctx, KeyFile, key)
}

func saveInputKey(ctx context.Context, filename string, key []byte) error {
	path, err := ProfileKeyPath(filename)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !useKeychain(filename) {
		return WritePrivateFile(path, key)
	}

	// Pass the secret on stdin. The service and account match the CLI keychain item.
	const script = `ObjC.import("Security");
ObjC.import("Foundation");
function run(args) {
    const ref = value => ObjC.castRefToObject(value);
    const query = $.NSMutableDictionary.alloc.init;
    query.setObjectForKey(ref($.kSecClassGenericPassword), ref($.kSecClass));
    query.setObjectForKey($(args[0]), ref($.kSecAttrService));
    query.setObjectForKey($("gx"), ref($.kSecAttrAccount));
    const data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
    const update = $.NSMutableDictionary.alloc.init;
    update.setObjectForKey(data, ref($.kSecValueData));
    let status = $.SecItemUpdate(query, update);
    if (status === -25300) {
        query.setObjectForKey(data, ref($.kSecValueData));
        status = $.SecItemAdd(query, null);
    }
    if (status !== 0) throw new Error("Keychain write failed");
}`
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", script, keyService(path))
	cmd.Stdin = bytes.NewReader(key)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("could not save the %s API key to macOS Keychain", keyProvider(filename))
	}
	return nil
}

func storeProfileKey(ctx context.Context, filename string, prompt func() ([]byte, error)) (string, error) {
	if filename == KeyFile && KeychainDisabled() {
		return "", errors.New("stored API keys are disabled by GX_DISABLE_KEYCHAIN")
	}
	path, err := ProfileKeyPath(filename)
	if err != nil {
		return "", err
	}
	if useKeychain(filename) {
		label := "AI Gateway"
		if filename == GeminiKeyFile {
			label = "Gemini"
		}
		if _, err := fmt.Fprintf(os.Stderr, "Paste %s API key (input hidden): ", label); err != nil {
			return "", err
		}
		cmd := exec.CommandContext(ctx, "/usr/bin/security", "add-generic-password", "-a", "gx", "-s", keyService(path), "-U", "-w")
		cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
		if cmd.Run() != nil {
			return "", errors.New("API key was not saved")
		}
		return "macOS Keychain", nil
	}
	key, err := prompt()
	defer clear(key)
	if filename == GeminiKeyFile {
		key = bytes.Trim(key, " \t\r\n")
	}
	if err != nil || !validProfileKey(filename, key) {
		return "", errors.New("API key was not saved")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "profile file", WritePrivateFile(path, key)
}

// WritePrivateFile stores a private profile record with the native Gateway encoding.
func WritePrivateFile(path string, key []byte) error {
	data, err := encodeKey(key)
	if err != nil {
		return err
	}
	defer clear(data)
	root := filepath.Dir(path)
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	dir, err := safepath.Open(root, true)
	if err != nil {
		return err
	}
	dir.Close()
	f, err := os.CreateTemp(root, ".gx-api-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return filelock.SyncDir(root)
}
