package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
)

// TeamLookup pins the credential and endpoint used to name and query a team.
type TeamLookup struct {
	ID          string
	origin, key string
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
		t.key = os.Getenv("AI_GATEWAY_API_KEY")
		kind, subject = "api_key", t.key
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
	return fetchCredits(ctx, t.origin, t.key)
}
