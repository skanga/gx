package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCatalogToolValidation(t *testing.T) {
	base := map[string]any{"name": "echo", "inputSchema": map[string]any{"type": "object"}}
	for _, tc := range []struct {
		field  string
		value  any
		reason string
	}{
		{"name", strings.Repeat("n", 257), unusableTool},
		{"description", strings.Repeat("é", 32769), unusableTool},
		{"title", strings.Repeat("x", 4096), ""},
		{"title", true, unusableTool},
		{"icons", []any{map[string]any{"src": "icon", "theme": "dark", "sizes": []any{"32x32"}}}, ""},
		{"icons", []any{map[string]any{"theme": "dark"}}, unusableTool},
		{"icons", []any{map[string]any{"src": "", "sizes": []any{1}}}, unusableTool},
		{"annotations", map[string]any{"readOnlyHint": "true"}, unusableTool},
		{"annotations", map[string]any{"readOnlyHint": false}, ""},
		{"_meta", nil, unusableTool},
		{"_meta", map[string]any{"extra": strings.Repeat("x", 128<<10)}, toolOverLimit},
		{"inputSchema", map[string]any{"type": "object", "$schema": "http://json-schema.org/draft-07/schema#"}, ""},
		{"inputSchema", map[string]any{"type": "object", "$schema": "https://example.invalid/schema"}, unusableTool},
		{"outputSchema", map[string]any{"type": "array"}, ""},
		{"outputSchema", false, unusableTool},
		{"outputSchema", map[string]any{"examples": make([]int, 4095)}, toolOverLimit},
		{"outputSchema", map[string]any{"examples": make([]int, 4094)}, ""},
	} {
		tool := map[string]any{"name": base["name"], "inputSchema": base["inputSchema"], tc.field: tc.value}
		raw, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		if _, reason := parseTool(raw, map[string]bool{}); reason != tc.reason {
			t.Errorf("%s: got %q, want %q", tc.field, reason, tc.reason)
		}
	}
	for _, tc := range []struct {
		field  string
		depth  int
		reason string
	}{
		{"outputSchema", 63, ""}, {"outputSchema", 64, toolOverLimit},
		{"_meta", 126, ""}, {"_meta", 127, toolOverLimit},
	} {
		raw := `{"name":"x","inputSchema":{"type":"object"},"` + tc.field + `":{"x":` + strings.Repeat("[", tc.depth) + "0" + strings.Repeat("]", tc.depth) + "}}"
		if _, reason := parseTool([]byte(raw), map[string]bool{}); reason != tc.reason {
			t.Errorf("%s depth %d: %q", tc.field, tc.depth, reason)
		}
	}
}

func TestCatalogDisplayTitle(t *testing.T) {
	for _, tc := range []struct{ title, annotation, want string }{
		{"  Echo  ", "Fallback", "Echo"},
		{"", "  Repeat  ", "Repeat"},
		{"two\nlines", "Repeat", "Repeat"},
		{"", "broken\x7ftext", ""},
		{strings.Repeat("a", 199) + "é", "", strings.Repeat("a", 199)},
	} {
		raw, err := json.Marshal(map[string]any{"name": "echo", "inputSchema": map[string]string{"type": "object"},
			"title": tc.title, "annotations": map[string]string{"title": tc.annotation}})
		if err != nil {
			t.Fatal(err)
		}
		tool, why := parseTool(raw, map[string]bool{})
		if why != "" || tool.displayTitle != tc.want {
			t.Errorf("title %q, annotation %q: %q (%s)", tc.title, tc.annotation, tool.displayTitle, why)
		}
	}
}
