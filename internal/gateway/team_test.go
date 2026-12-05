package gateway

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestTeamIdentity(t *testing.T) {
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("GX_GATEWAY_BASE_URL", "")
	t.Setenv("AI_GATEWAY_API_KEY", "key-one")
	first := CurrentTeam().ID
	if len(first) != 32 || strings.Contains(first, "key") {
		t.Fatal(first)
	}
	t.Setenv("AI_GATEWAY_API_KEY", "key-two")
	if CurrentTeam().ID == first {
		t.Fatal("changing API key reused team")
	}
	token := func(claims, sig string) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + "." + sig
	}
	claims := `{"owner_id":"team","project_id":"project"}`
	t.Setenv("VERCEL_OIDC_TOKEN", token(claims, "v1"))
	oidc := CurrentTeam().ID
	t.Setenv("VERCEL_OIDC_TOKEN", token(claims, "v2"))
	if len(oidc) != 32 || oidc == first || CurrentTeam().ID != oidc {
		t.Fatal("renewed OIDC team")
	}
	t.Setenv("VERCEL_OIDC_TOKEN", token(`{"owner_id":"other","project_id":"project"}`, "v2"))
	if CurrentTeam().ID == oidc {
		t.Fatal("OIDC team collision")
	}
	t.Setenv("VERCEL_OIDC_TOKEN", token(`{"owner_id":"team"}`, "v2"))
	if CurrentTeam().ID != "" {
		t.Fatal("unidentifiable token persisted")
	}
}
