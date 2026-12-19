package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// TeamLookup pins the credential and endpoint used to name and query a team.
type TeamLookup struct {
	ID            string
	origin, key   string
	loginID, team string
}

func CurrentTeam() TeamLookup {
	origin, err := Origin()
	if err != nil {
		return TeamLookup{}
	}
	auth, err := resolveCredential(context.Background(), false)
	if err != nil {
		return TeamLookup{}
	}
	return teamLookup(origin, auth)
}

func teamLookup(origin string, auth RequestAuth) TeamLookup {
	t := TeamLookup{origin: origin, key: auth.Key, loginID: auth.loginID, team: auth.Team}
	kind, subject := "oidc", ""
	if auth.Source != "Vercel OIDC" {
		kind, subject = "api_key", auth.Key
		if auth.loginID != "" {
			kind, subject = "vercel_login", auth.loginID
			if auth.Team != "" {
				kind, subject = "vercel_team", auth.Team
			}
		}

	} else if len(auth.Key) <= 16<<10 {
		parts := strings.Split(auth.Key, ".")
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
		return fetchCredits(ctx, t.origin, t.key, t.team)
	}
	auth, err := RequestCredential(ctx)
	if err != nil {
		return Credits{}, err
	}
	if auth.loginID != t.loginID || auth.Team != t.team {
		return Credits{}, errors.New("Gateway credential changed during team lookup")
	}
	return fetchCredits(ctx, t.origin, auth.Key, auth.Team)
}
