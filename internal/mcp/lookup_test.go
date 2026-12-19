package mcp

import (
	"gx/internal/model"

	"encoding/json"
	"strings"
	"testing"
)

func TestShellLookupHelpTypesAndTerminalText(t *testing.T) {
	m := Match{
		Name:        "mcp_fixture_find",
		Description: model.ContextScalar("Find <items>.\n\nServer instructions: a\x1bb\u0085c.\v"),
		Arguments:   json.RawMessage(`{"type":"object","required":["team"],"properties":{"team":{"type":"string","description":"Team key"},"labels":{"type":"array","items":{"type":["string","number"]}},"filter":{"type":"object","required":["id"],"properties":{"id":{"type":"integer"},"done":{"type":"boolean"}}},"sort":{"enum":["new","old"]},"odd key":{"const":null}}}`),
	}
	want := "mcp_fixture_find\nFind <items>.\n\nServer instructions: a\\x1bb\\u{0085}c.\n\nArguments, as one JSON object:\n" +
		"  team: string" + strings.Repeat(" ", len("filter?: {id: integer, done?: boolean}")-len("team: string")+2) + "Team key\n" +
		"  labels?: (string | number)[]\n  filter?: {id: integer, done?: boolean}\n  sort?: \"new\" | \"old\"\n  \"odd key\"?: null\n"
	if got := lookupHelp(m); got != want {
		t.Errorf("help:\n%s\nwant:\n%s", got, want)
	}
	if got := inline(strings.Repeat("é", 100), 160); got != strings.Repeat("é", 78)+"..." {
		t.Errorf("line truncated to %q", got)
	}
}
