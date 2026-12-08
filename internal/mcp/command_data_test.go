package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCommandProjection(t *testing.T) {
	m := Match{Server: "srv", Name: "mcp_srv_tool"}
	for _, tc := range []struct {
		content, structured string
		limit               int
		want                string
	}{
		{`[{"type":"text","text":"hi"}]`, "", 1024, "hi\n"},
		{`[]`, `{"s":"a\u0000b","n":1e400,"neg":-0.0,"x":1.10}`, 1024, "{\"s\":\"binary or non-utf8 tool output omitted (3 bytes)\",\"n\":1e400,\"neg\":-0.0,\"x\":1.10}\n"},
		{`[{"type":"image","data":"iVBORw0KGgo=","mimeType":"image/png"}]`, "", 1024, `{"content":[{"type":"image","mimeType":"image/png","delivery":"image content"}],"isError":false}` + "\n"},
		{`[{"type":"resource","resource":{"uri":"file:///x","blob":"aGlkZGVu","mimeType":"text/plain"}}]`, "", 1024, `{"content":[{"type":"resource","resource":{"uri":"file:///x","mimeType":"text/plain","delivery":"binary resource content was not sent to the model"}}],"isError":false}` + "\n"},
		{`[{"type":"text","text":"` + strings.Repeat("0123456789", 19) + `"}]`, "", 260, "0123456789012345678901234\n... [mcp tool result truncated for srv/mcp_srv_tool: original 293 bytes; cap is 260 bytes]\n"},
	} {
		r := map[string]json.RawMessage{"content": json.RawMessage(tc.content)}
		if tc.structured != "" {
			r["structuredContent"] = json.RawMessage(tc.structured)
		}
		got, err := commandData(m, r, tc.limit)
		if err != nil || got != tc.want {
			t.Errorf("got %q, %v; want %q", got, err, tc.want)
		}
	}
	for _, input := range []string{`"\ud800"`, `"\udc00"`, strings.Repeat("[", 128) + strings.Repeat("]", 128)} {
		if _, err := commandJSON([]byte(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestToolResultContentBounds(t *testing.T) {
	const block = `{"type":"text","text":"ok"}`
	const resource = `{"type":"resource","resource":{"uri":"memory:report","text":`
	for _, tc := range []struct {
		name, blocks string
		valid        bool
	}{
		{"256 items", strings.Repeat(block+",", 255) + block, true},
		{"257 items", strings.Repeat(block+",", 256) + block, false},
		{"invalid image base64", `{"type":"image","mimeType":"image/png","data":"bad!"}`, false},
		{"audio without MIME", `{"type":"audio","data":"AA=="}`, false},
		{"resource without URI", `{"type":"resource","resource":{"text":"note"}}`, false},
		{"resource with null text and blob", resource + `null,"blob":"YQ=="}}`, false},
		{"resource link without name", `{"type":"resource_link","uri":"memory:report"}`, false},
		{"invalid link icons", `{"type":"resource_link","uri":"u","name":"n","icons":[{"theme":"blue"}]}`, false},
		{"resource link uint64 size", `{"type":"resource_link","uri":"u","name":"n","size":18446744073709551615.0}`, true},
		{"resource link size overflow", `{"type":"resource_link","uri":"u","name":"n","size":18446744073709551616}`, false},
		{"fractional resource link size", `{"type":"resource_link","uri":"u","name":"n","size":0.9}`, false},
		{"resource link", `{"type":"resource_link","uri":"file:///report","name":"report"}`, true},
		{"resource with text and blob", resource + `"note","blob":"YQ=="}}`, false},
		{"unknown type", `{"type":"video"}`, false},
		{"unknown embedded text type", resource + `42}}`, false},
		{"null embedded text", resource + `null}}`, false},
		{"text exactly at limit", `{"type":"text","text":"` + strings.Repeat("x", 8<<20) + `"}`, true},
		{"text too long", `{"type":"text","text":"` + strings.Repeat("x", (8<<20)+1) + `"}`, false},
		{"embedded text too long", resource + `"` + strings.Repeat("x", (8<<20)+1) + `"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := map[string]json.RawMessage{"content": json.RawMessage("[" + tc.blocks + "]")}
			_, modelErr := formatCallResult(Match{}, result, nil)
			_, shellErr := commandData(Match{}, result, maxMessageBytes)
			if (modelErr == nil) != tc.valid || (shellErr == nil) != tc.valid {
				t.Fatalf("model error %v, shell error %v", modelErr, shellErr)
			}
		})
	}
}
