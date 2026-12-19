package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOAuthServerSettings(t *testing.T) {
	storage, cwd := t.TempDir(), t.TempDir()
	const variable = "GX_MCP_FIXTURE_OAUTH_SECRET"
	t.Setenv(variable, "initial-secret")
	raw := json.RawMessage(`{"type":"http","url":"https://example.com/mcp","oauth":{"client_id":"fixture","client_secret_env":"GX_MCP_FIXTURE_OAUTH_SECRET","callback_port":33418,"scopes":["tools.read","tools.call"],"issuer":"https://issuer.example","resource":"https://example.com","client_metadata_url":"https://example.com/client.json"}}`)
	data, err := json.Marshal(map[string]any{"mcpServers": map[string]json.RawMessage{"docs": raw}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(storage, "mcp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	inventory := func() Server {
		t.Helper()
		rows, _, err := Inventory(storage, cwd)
		if err != nil || len(rows) != 1 {
			t.Fatalf("inventory: %v (%d rows)", err, len(rows))
		}
		return rows[0]
	}
	first := inventory()
	if first.Status != "not_started" || first.oauth.CallbackPort != 33418 || first.oauth.ClientID != "fixture" || strings.Join(first.oauth.Scopes, " ") != "tools.read tools.call" || first.oauthSecret != "initial-secret" {
		t.Fatal("OAuth settings were not resolved")
	}
	t.Setenv(variable, "rotated-secret")
	next := inventory()
	if next.identity == first.identity || next.oauthSecret != "rotated-secret" {
		t.Fatal("secret rotation did not change the resolved definition")
	}
	var out, notes bytes.Buffer
	if err = Command(context.Background(), storage, cwd, []string{"list", "--json"}, &out, &notes); err != nil || strings.Contains(out.String()+notes.String(), "rotated-secret") {
		t.Fatal("inventory disclosed credentials or failed")
	}
	if err = os.Unsetenv(variable); err != nil {
		t.Fatal(err)
	}
	if s := inventory(); s.Status != "missing_env" || s.missing != variable {
		t.Fatal("missing OAuth client secret did not hold server")
	}
}

func TestOAuthConfigRefusals(t *testing.T) {
	for _, value := range []string{`null`, `[]`, `{"client_id":" "}`, `{"callback_port":0}`, `{"callback_port":65536}`, `{"callback_port":null}`, `{"client_secret_env":"SECRET"}`, `{"client_secret_env":"bad-name","client_id":"x"}`, `{"scopes":[null]}`, `{"resource":"https://[::1]bad:80/mcp"}`, `{"client_metadata_url":"https://example.com:/doc"}`, `{"client_metadata_url":"https://example.com////"}`, `{"client_metadata_url":"http://localhost/doc"}`, `{"client_metadata_url":"https://example.com/doc\r\nx"}`} {
		if _, err := parseOAuthConfig(json.RawMessage(value)); err != invalidOAuth {
			t.Errorf("%s accepted", value)
		}
	}
}
