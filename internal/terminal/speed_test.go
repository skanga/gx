package terminal

import (
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/provider"
	"gx/internal/session"
)

// Ported from fx/src/core/config/model_capabilities.zig and
// fx/tests/e2e/ultrafast-fake-gateway.test.ts.
func TestSpeedCatalogDecisions(t *testing.T) {
	for _, tc := range []struct {
		protocol, id, command string
		listed, requested     bool
		want                  string
	}{
		{"gateway", "openai/missing", "/fast on", false, false, "cannot confirm that this model has a fast mode"},
		{"codex", "unknown", "/fast on", false, false, "cannot confirm that this model has a fast mode"},
		{"grok", "unknown", "/fast on", false, false, "cannot confirm that this model has a fast mode"},
		{"google", "gemini", "/fast on", false, false, "does not come with a fast mode"},
		{"gateway", "openai/plain", "/fast on", true, false, "does not come with a fast mode"},
		{"gateway", "openai/missing", "/ultrafast on", false, false, "cannot confirm that this model has an Ultrafast mode"},
		{"gateway", "openai/missing", "/ultrafast status", false, false, "requested: off"},
		{"gateway", "openai/plain", "/ultrafast status", true, true, "requested: on"},
		{"gateway", "openai/plain", "/ultrafast on", true, true, "requested on"},
		{"gateway", "other/unlisted", "/ultrafast on", false, false, "does not come with an Ultrafast mode"},
		{"gateway", "partner/model", "/ultrafast on", true, true, "requested on"},
		{"gateway", "openai/unlisted", "/ultrafast on", false, true, "requested on"},
		{"codex", "openai/plain", "/ultrafast status", false, true, "requested: on"},
	} {
		t.Run(tc.protocol+tc.id+tc.command, func(t *testing.T) {
			var out strings.Builder
			s := session.NewEphemeral(t.TempDir())
			client := &provider.Client{Protocol: tc.protocol, Model: tc.id}
			term := Terminal{Agent: &agent.Agent{Session: s, Provider: client}, Model: tc.id, Out: &out, UltrafastOverride: &tc.requested}
			var catalog []provider.CatalogModel
			if tc.listed {
				catalog = []provider.CatalogModel{{ID: tc.id, Capabilities: &provider.Capabilities{}}}
			}
			term.speedCommand(tc.command, client, catalog, true)
			if !strings.Contains(out.String(), tc.want) || term.ultrafastMode() != tc.requested || s.FastMode(nil, false) {
				t.Errorf("got %q, want %q and unchanged speed", out.String(), tc.want)
			}
		})
	}
}

func TestGrokFastCatalogSelection(t *testing.T) {
	var out strings.Builder
	s := session.NewEphemeral(t.TempDir())
	client := &provider.Client{Protocol: "grok", Model: "grok-fixture"}
	term := Terminal{Agent: &agent.Agent{Session: s, Provider: client}, Model: client.Model, launchModel: client.Model, Out: &out}
	term.bindRequestSpeed(client, s)
	rows := []provider.CatalogModel{{ID: client.Model, Capabilities: &provider.Capabilities{Fast: true}}}
	term.speedCommand("/fast on", client, rows, true)
	if !client.FastMode() || !strings.Contains(out.String(), "Fast mode: on") {
		t.Fatal(out.String())
	}
	if term.speedCommand("/fast off", client, nil, false) != "" || client.FastMode() {
		t.Fatal("disable required catalog")
	}
}
