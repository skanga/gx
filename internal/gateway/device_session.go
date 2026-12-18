package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/filelock"
)

const LoginFile = "vercel-auth.json"

var errLoginExpired = errors.New("Vercel session expired; run gx login vercel")

type loginRefreshError struct{ error }

func (e loginRefreshError) Unwrap() error { return e.error }

func SignInRequired(err error) bool {
	return errors.Is(err, errLoginExpired) || errors.Is(err, oauthFailure("invalid_grant")) || errors.Is(err, oauthFailure("expired_token"))
}

type deviceSession struct {
	Preferred bool   `json:"prefer_login,omitempty"`
	TeamID    string `json:"team_id,omitempty"`
	TeamSlug  string `json:"team_slug,omitempty"`
	ID        string `json:"login_id"`
	Issuer    string `json:"issuer"`
	Client    string `json:"client_id"`
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token,omitempty"`
	Expires   int64  `json:"expires_at"`
}

func (s *deviceSession) apply(g tokenGrant) error {
	if !strings.EqualFold(g.Type, "Bearer") || !validKey([]byte(g.Access)) || g.Refresh != "" && !validKey([]byte(g.Refresh)) || g.Expires <= 0 || g.Expires > 10*365*86400 {
		return errors.New("invalid Vercel token grant")
	}
	s.Access = g.Access
	if g.Refresh != "" {
		s.Refresh = g.Refresh
	}
	s.Expires = time.Now().Unix() + g.Expires
	return nil
}

func loginPath() (string, error) {
	p, err := keyPath()
	return filepath.Join(filepath.Dir(p), LoginFile), err
}
func writeLogin(path string, s deviceSession) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	defer clear(data)
	return WritePrivateFile(path, data)
}
func (s *deviceSession) newID() error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	s.ID = hex.EncodeToString(id[:])
	return nil
}

func saveDeviceLogin(ctx context.Context, s deviceSession) error {
	if err := s.newID(); err != nil {
		return err
	}
	path, err := loginPath()
	if err != nil {
		return err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeLogin(path, s)
}
func readLogin(path string) (s deviceSession, err error) {
	if _, err = os.Lstat(path); err != nil {
		return
	}
	data, err := ReadSessionFile(path, 64<<10)
	if err != nil {
		return s, err
	}
	defer clear(data)
	if json.Unmarshal(data, &s) != nil || !validKey([]byte(s.Access)) || s.Refresh != "" && !validKey([]byte(s.Refresh)) || len(s.ID) != 32 || s.Client == "" || s.Expires <= 0 || s.TeamID != "" && !teamIdentifier.MatchString(s.TeamID) {
		return s, errors.New("invalid Vercel session")
	}
	// A malformed display label must never reach the terminal or prevent
	// authentication with an otherwise valid team ID.
	if !teamIdentifier.MatchString(s.TeamSlug) {
		s.TeamSlug = ""
	}
	return
}
func savedLoginCredential(ctx context.Context, refresh bool) (deviceSession, bool, error) {
	return reloadLogin(ctx, refresh, nil)
}

// A refused access token needs a refresh even when its local expiry is in the
// future. Recheck under the file lock before spending the refresh token.
func reloadLogin(ctx context.Context, refresh bool, refused *RequestAuth) (deviceSession, bool, error) {
	path, err := loginPath()
	if err != nil {
		return deviceSession{}, false, err
	}
	s, err := readLogin(path)
	if errors.Is(err, os.ErrNotExist) {
		return deviceSession{}, false, nil
	}
	if err != nil {
		return deviceSession{}, false, errors.New("could not read saved Vercel login")
	}
	issuer, err := issuerURL()
	if err != nil || issuer != s.Issuer {
		return deviceSession{}, false, errors.New("saved Vercel login belongs to a different issuer")
	}
	needsRefresh := func(s deviceSession) bool {
		return time.Now().Unix() >= s.Expires || refused != nil && s.Access == refused.Key && s.TeamID == refused.Team && s.ID == refused.loginID
	}
	if !refresh || !needsRefresh(s) {
		return s, true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return deviceSession{}, false, err
	}
	defer lock.Close()
	s, err = readLogin(path)
	if errors.Is(err, os.ErrNotExist) {
		return deviceSession{}, false, nil
	}
	if err != nil || issuer != s.Issuer {
		return deviceSession{}, false, errors.New("could not reload saved Vercel login")
	}
	if !needsRefresh(s) {
		return s, true, nil
	}
	if s.Refresh == "" {
		return deviceSession{}, false, errLoginExpired
	}
	m, err := discoverIssuer(ctx, issuer)
	if err != nil {
		return deviceSession{}, false, loginRefreshError{err}
	}
	var grant tokenGrant
	if err := oauthJSON(ctx, m.Token, url.Values{"client_id": {s.Client}, "grant_type": {"refresh_token"}, "refresh_token": {s.Refresh}}, &grant); err != nil {
		return deviceSession{}, false, loginRefreshError{err}
	}
	if err := s.apply(grant); err != nil {
		return deviceSession{}, false, loginRefreshError{err}
	}
	if err := writeLogin(path, s); err != nil {
		return deviceSession{}, false, err
	}
	return s, true, nil
}
