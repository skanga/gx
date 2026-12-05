package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
)

// TeamLookup pins the credential and endpoint used to name and query a team.
type TeamLookup struct {
	ID          string
	origin, key string
	loginID     string
}

func CurrentTeam() TeamLookup {
	origin, err := Origin()
	if err != nil {
		return TeamLookup{}
	}
	oidc := os.Getenv("VERCEL_OIDC_TOKEN")
	t := TeamLookup{origin: origin, key: oidc}
	kind, subject := "oidc", ""
	if oidc == "" {
		var source string
		t.key, source, _ = LocalCredential()
		kind, subject = "api_key", t.key
		if source == "Vercel login" {
			path, err := loginPath()
			if err != nil {
				return TeamLookup{}
			}
			session, err := readLogin(path)
			if err != nil || session.Access != t.key {
				return TeamLookup{}
			}
			t.loginID = session.ID
			kind, subject = "vercel_login", session.ID
		}
	} else if len(oidc) <= 16<<10 {
		parts := strings.Split(oidc, ".")
		if len(parts) == 3 {
			data, err := base64.RawURLEncoding.DecodeString(parts[1])
			var claims struct {
				Owner   string `json:"owner_id"`
				Project string `json:"project_id"`
			}
			if err == nil && json.Unmarshal(data, &claims) == nil && claims.Owner != "" && claims.Project != "" && !strings.ContainsRune(claims.Owner+claims.Project, 0) {
				subject = claims.Owner + "\x00" + claims.Project
			}
		}
	}
	if subject != "" {
		tenant := ""
		if origin != defaultOrigin {
			tenant = origin
		}
		digest := sha256.Sum256([]byte(kind + "\x00" + subject + "\x00" + tenant))
		t.ID = hex.EncodeToString(digest[:16])
	}
	return t
}

func (t TeamLookup) Credits(ctx context.Context) (Credits, error) {
	if t.loginID == "" {
		return fetchCredits(ctx, t.origin, t.key)
	}
	key, _, err := ResolveCredential(ctx)
	if err != nil {
		return Credits{}, err
	}
	current := CurrentTeam()
	if current.loginID != t.loginID || current.key != key {
		return Credits{}, errors.New("Gateway credential changed during team lookup")
	}
	return fetchCredits(ctx, t.origin, key)
}
