package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

// A refresh can rotate the grant. Hold the same lock as login and logout and
// finish storing the replacement even if the initiating request is cancelled.
func currentGrokSession(ctx context.Context, path string) (grokSession, error) {
	return refreshGrokSession(ctx, path, "", "")
}

func refreshGrokSession(ctx context.Context, path, rejected, accountID string) (grokSession, error) {
	if _, err := os.Lstat(path); err != nil {
		return grokSession{}, err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return grokSession{}, err
	}
	defer lock.Close()
	s, err := readGrokSession(path)
	if err != nil {
		return grokSession{}, err
	}
	if accountID != "" && s.Account != accountID {
		return grokSession{}, ErrGrokLoginRequired
	}
	if s.Token != rejected && *s.Expires > time.Now().Add(time.Minute).UnixMilli() {
		return s, nil
	}
	if err := safepath.CheckLoginFile(path); err != nil {
		return grokSession{}, err
	}
	if err := ctx.Err(); err != nil {
		return grokSession{}, err
	}
	mutation := context.WithoutCancel(ctx)
	retire := func(cause error) (grokSession, error) {
		if err := os.Remove(path); err != nil {
			return grokSession{}, errors.Join(cause, err)
		}
		return grokSession{Account: s.Account}, errors.Join(cause, ErrGrokLoginRequired, filelock.SyncDir(filepath.Dir(path)))
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.Refresh}, "client_id": {grokClientID}}
	team, err := grokTeamID(s.Token)
	if err != nil {
		return retire(err)
	}
	if team != "" {
		form.Set("principal_type", "Team")
		form.Set("principal_id", team)
	}
	var grant struct {
		Access  string          `json:"access_token"`
		Refresh json.RawMessage `json:"refresh_token"`
		Expires int64           `json:"expires_in"`
	}
	err = grokJSON(mutation, "POST", "/oauth2/token", form, "", &grant)
	if errors.Is(err, errGrokGrantRejected) || errors.Is(err, errInvalidGrokResponse) {
		return retire(err)
	}
	if err != nil {
		return grokSession{}, err
	}
	if len(grant.Refresh) > 0 {
		var rotated string
		if json.Unmarshal(grant.Refresh, &rotated) != nil || !validPendingToken(rotated) {
			return retire(errInvalidGrokResponse)
		}
		s.Refresh = rotated
	}
	now := time.Now().UnixMilli()
	if !validKey([]byte(grant.Access)) || grant.Expires <= 0 || grant.Expires > (math.MaxInt64-now)/1000 {
		return retire(errInvalidGrokResponse)
	}
	account, err := grokAccountID(mutation, grant.Access)
	if err != nil {
		return retire(err)
	}
	if account != s.Account {
		return retire(errors.New("refreshed Grok token belongs to a different account"))
	}
	s.Token = grant.Access
	expires := now + grant.Expires*1000
	s.Expires = &expires
	data, err := json.Marshal(s)
	if err != nil {
		return retire(err)
	}
	defer clear(data)
	if err := WritePrivateFile(path, data); err != nil {
		return retire(err)
	}
	if err := ctx.Err(); err != nil {
		return grokSession{}, err
	}
	return s, nil
}

// GrokAccess is the identity accepted by the subscription proxy.
type GrokAccess struct {
	Token, Account string
	Expires        time.Time
}

var ErrGrokLoginRequired = errors.New("run gx login grok")

func GrokCredential(ctx context.Context, rejected, accountID string) (GrokAccess, error) {
	path, err := ProfileKeyPath("grok-auth.json")
	if err != nil {
		return GrokAccess{}, err
	}
	s, err := refreshGrokSession(ctx, path, rejected, accountID)
	return grokAccess(s, err)
}

func LocalGrokCredential() (GrokAccess, error) {
	path, err := ProfileKeyPath("grok-auth.json")
	if err != nil {
		return GrokAccess{}, err
	}
	s, err := readGrokSession(path)
	return grokAccess(s, err)
}

func grokAccess(s grokSession, err error) (GrokAccess, error) {
	if os.IsNotExist(err) {
		return GrokAccess{}, ErrGrokLoginRequired
	}
	if err != nil {
		return GrokAccess{Account: s.Account}, err
	}
	return GrokAccess{s.Token, s.Account, time.UnixMilli(*s.Expires)}, nil
}
