package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReviewSchemaUsesDiscoveredToolAndDescription(t *testing.T) {
	r := Runtime{aliases: map[string]Match{"mcp_demo": {Name: "mcp_demo", Description: "A & B", Arguments: json.RawMessage(`{ "type": "object" }`)}}}
	want := `{"type":"function","name":"mcp_demo","description":"A &amp; B","inputSchema":{"type":"object"}}`
	if got := r.ReviewSchema("mcp_demo"); got != want {
		t.Fatal(got)
	}
	if got := r.ReviewSchema("unseen"); got != "" {
		t.Fatal(got)
	}
}

func TestDefaultSelectedSchemaBoundary(t *testing.T) {
	var r Runtime
	m := Match{Name: "mcp_fixture_read", Arguments: json.RawMessage(`{"type":"object"}`)}
	empty, err := r.selectedSchema(m)
	if err != nil {
		t.Fatal(err)
	}
	m.Description = strings.Repeat("x", (64<<10)-len(empty))
	schema, err := r.selectedSchema(m)
	if err != nil || len(schema) != 64<<10 {
		t.Fatalf("at default limit: %d bytes, %v", len(schema), err)
	}
	m.Description += "x"
	if schema, err = r.selectedSchema(m); err == nil || schema != "" || !strings.Contains(err.Error(), `"observed_bytes":65537`) || !strings.Contains(err.Error(), `"source":"compiled default"`) {
		t.Fatalf("over default limit: %d bytes, %v", len(schema), err)
	}
}
