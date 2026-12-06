package mcp

import (
	"encoding/json"
	"testing"
)

func TestReviewSchemaUsesDiscoveredToolAndDescription(t *testing.T) {
	r := Runtime{aliases: map[string]Match{"mcp_demo": {Description: "A & B", Arguments: json.RawMessage(`{ "type": "object" }`)}}}
	want := `{"type":"function","name":"mcp_demo","description":"A &amp; B","inputSchema":{"type":"object"}}`
	if got := r.ReviewSchema("mcp_demo"); got != want {
		t.Fatal(got)
	}
	if got := r.ReviewSchema("unseen"); got != "" {
		t.Fatal(got)
	}
}
