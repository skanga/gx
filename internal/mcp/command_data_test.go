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
		{`[{"type":"image","data":"bytes","mimeType":"image/png"}]`, "", 1024, `{"content":[{"type":"image","mimeType":"image/png","delivery":"image content"}],"isError":false}` + "\n"},
		{`[{"type":"resource","resource":{"uri":"file:///x","blob":"hidden","mimeType":"text/plain"}}]`, "", 1024, `{"content":[{"type":"resource","resource":{"uri":"file:///x","mimeType":"text/plain","delivery":"binary resource content was not sent to the model"}}],"isError":false}` + "\n"},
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
