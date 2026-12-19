package mcp

import (
	"encoding/json"
	"testing"
)

func TestPermissionIdentityRequiresSameDiscovery(t *testing.T) {
	const alias = "mcp_fixture_echo"
	m := Match{Server: "fixture", Name: alias, wireName: "echo", Arguments: json.RawMessage(`{"type":"object"}`)}
	r := Runtime{servers: []Server{{Name: m.Server, File: "mcp.json"}}, aliases: map[string]Match{alias: m}}
	id := r.PermissionIdentity(alias)
	if len(id) != 64 || id != r.PermissionIdentity(alias) || r.PermissionIdentity("mcp_fixture_unknown") != "" {
		t.Fatal(id)
	}
	r.servers[0].identity[0]++
	if r.PermissionIdentity(alias) == id {
		t.Fatal("server change reused permission")
	}
	r.servers[0].identity[0]--
	m.Arguments = json.RawMessage(`{"type":"object","required":["text"]}`)
	r.aliases[alias] = m
	if got := r.PermissionIdentity(alias); got == id || got == "" {
		t.Fatal("schema change did not give a distinct identity")
	}
	r.HiddenTool = func(string) bool { return true }
	if r.PermissionIdentity(alias) != "" {
		t.Fatal("hidden tool can be remembered")
	}
}
