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

func TestResultMetadata(t *testing.T) {
	const limit = 128 << 10
	const text = `{"type":"text","text":"ok",`
	const resource = `{"type":"resource","resource":{"uri":"memory:r","text":"ok","_meta":`
	for _, tc := range []struct {
		name, item string
		want       error
	}{
		{"audience and priority", text + `"annotations":{"audience":["user","assistant"],"priority":1e0,"lastModified":"","ext":null}}`, nil},
		{"null audience", text + `"annotations":{"audience":null}}`, errInvalidContent},
		{"empty audience", text + `"annotations":{"audience":[]}}`, nil},
		{"repeated audience", text + `"annotations":{"audience":["user","user"]}}`, nil},
		{"unknown audience", text + `"annotations":{"audience":["tool"]}}`, errInvalidContent},
		{"long audience", text + `"annotations":{"audience":["user","user","user"]}}`, errInvalidContent},
		{"priority below zero", text + `"annotations":{"priority":-0.01}}`, errInvalidContent},
		{"priority above one", text + `"annotations":{"priority":1.01}}`, errInvalidContent},
		{"priority as string", text + `"annotations":{"priority":"1"}}`, errInvalidContent},
		{"null annotations", text + `"annotations":null}`, errInvalidContent},
		{"long lastModified", text + `"annotations":{"lastModified":"` + strings.Repeat("é", 2049) + `"}}`, errInvalidContent},
		{"extension casing", text + `"Annotations":false,"_META":0}`, nil},
		{"non-object metadata", text + `"_meta":[]}`, errInvalidContent},
		{"nested resource metadata", resource + `42}}`, errInvalidContent},
		{"full metadata", text + `"_meta":{"x":"` + strings.Repeat("a", limit-8) + `"}}`, nil},
		{"full escaped metadata", text + `"_meta": { "x":"` + strings.Repeat(`\u003c`, limit-8) + `"}}`, nil},
		{"full surrogate pairs", text + `"_meta":{"x":"` + strings.Repeat(`\ud83d\ude00`, (limit-8)/4) + `"}}`, nil},
		{"extra slash", text + `"_meta":{"x":"` + strings.Repeat(`\ud83d\ude00`, (limit-8)/4) + `\/"}}`, errMetadataLimit},
		{"oversized metadata", text + `"_meta":{"x":"` + strings.Repeat("a", limit-7) + `"}}`, errMetadataLimit},
		{"oversized annotations", text + `"annotations":{"x":"` + strings.Repeat("a", limit-7) + `"}}`, errMetadataLimit},
		{"oversized resource metadata", resource + `{"x":"` + strings.Repeat("a", limit-7) + `"}}}`, errMetadataLimit},
		{"metadata before display masking", text + `"_meta":{"x":"\u0000` + strings.Repeat("a", limit) + `"}}`, errMetadataLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := map[string]json.RawMessage{"content": json.RawMessage("[" + tc.item + "]")}
			_, modelErr := formatCallResult(Match{}, result, nil)
			_, shellErr := commandData(Match{}, result, maxMessageBytes)
			if modelErr != tc.want || shellErr != tc.want {
				t.Fatalf("model error %v, shell error %v, want %v", modelErr, shellErr, tc.want)
			}
		})
	}
}

func TestProjectedResultMetadata(t *testing.T) {
	result := map[string]json.RawMessage{
		"content":           json.RawMessage(`[{"type":"text","text":"ok","_meta":{"ext":"ab\u0000c"}}]`),
		"structuredContent": json.RawMessage(`{"ext":"a\u0000b","n":9007199254740993}`),
	}
	got, err := formatCallResult(Match{}, result, nil)
	if err != nil || !strings.Contains(got, "non-utf8 tool output omitted (4 bytes)") || !strings.Contains(got, "non-utf8 tool output omitted (3 bytes)") || !strings.Contains(got, "9007199254740993") || strings.Contains(got, `\u0000`) {
		t.Fatalf("model received %s, err=%v", got, err)
	}
}

func TestResourceExtensionCasing(t *testing.T) {
	item := `{"type":"resource","resource":{"uri":"memory:test","text":"ok","Blob":"extension","MimeType":"image/gif"}}`
	result := map[string]json.RawMessage{"content": json.RawMessage("[" + item + "]")}
	shell, shellErr := commandData(Match{}, result, maxMessageBytes)
	model, modelErr := formatCallResult(Match{}, result, nil)
	if modelErr != nil || shellErr != nil || !strings.Contains(shell, item) || !strings.Contains(model, item) {
		t.Fatalf("shell %s, %v; model %s, %v", shell, shellErr, model, modelErr)
	}
}
