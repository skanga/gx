package mcp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestToolProtocolErrorData(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"code":-32603,"message":"bad","data":"detail"}`, `MCP protocol error -32603: bad; data="detail"`},
		{`{"code":-32603,"message":"bad","data":[ 1, 2 ]}`, `MCP protocol error -32603: bad; data=[1,2]`},
		{`{"code":-32603,"message":"bad","data":null}`, `MCP protocol error -32603: bad`},
		{`{"code":-32042,"message":"open URL","data":{"secret":"x"}}`, `MCP protocol error -32042: open URL`},
	} {
		_, err := rpcResult(map[string]json.RawMessage{"error": json.RawMessage(tc.raw)})
		var rpc *responseError
		if !errors.As(err, &rpc) {
			t.Fatal(err)
		}
		d := newToolProtocolError(rpc)
		if d.Diagnostic() != tc.want || strings.Contains(d.Error(), "data=") {
			t.Fatalf("%q / %q", d.Diagnostic(), d.Error())
		}
	}
	deep := strings.Repeat("[", 129) + strings.Repeat("]", 129)
	if boundErrorData(json.RawMessage(deep)) != "" {
		t.Fatal("included over-depth error data")
	}
	raw, _ := json.Marshal(strings.Repeat("🌍\n\"", 5000))
	bounded := boundErrorData(raw)
	var cut string
	if err := json.Unmarshal([]byte(bounded), &cut); err != nil || len(bounded) > 8192+64 || !strings.Contains(cut, "[data truncated:") {
		t.Fatalf("invalid bounded JSON: len %d, %v", len(bounded), err)
	}
}
func TestRejectedArgumentDiagnostic(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`validation: [{"expected":"integer","received":"string","path":["items",2,"count"]},{"expected":"boolean","path":[]}]`, "arguments rejected: items[2].count is a string, the schema wants an integer; the arguments object must be a boolean"},
		{`validating /properties/filter/properties/env: type: 123 has type "number", want "string"`, "arguments rejected: filter.env is a number, the schema wants a string"},
		{"invalid params", "the server rejected the call's parameters (-32602)"},
	} {
		if got := rejectedArguments(tc.input); got != tc.want {
			t.Errorf("%q: got %q", tc.input, got)
		}
	}
}

func TestRejectedSDKArguments(t *testing.T) {
	const fallback = "the server rejected the call's parameters (-32602)"
	for _, tc := range []struct{ input, want string }{
		{`validating /properties/ns:id: type: "x" has type "string", want   ["integer","null"] ignored`, `arguments rejected: ns:id is a string, the schema wants ["integer","null"]`},
		{`validating /properties/id: has type "string", want "unfinished`, fallback},
		{`validating /properties/id: has type "string", want [unfinished`, fallback},
		{`[{"expected":"integer","received":false,"path":{}},{"expected":"string","path":["items",null,3]}]`, "arguments rejected: the arguments object must be an integer; items[3] must be a string"},
		{`[{"Expected":"integer"}]`, fallback},
		{`[{"expected":"number","path":["a"]},{"expected":"number","path":["b"]},{"expected":"number","path":["c"]},{"expected":"number","path":["d"]}]`, "arguments rejected: a must be a number; b must be a number; c must be a number; and more"},
		{`[{"expected":"boolean","path":["a\n  b"]}]`, "arguments rejected: a b must be a boolean"},
	} {
		if got := rejectedArguments(tc.input); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.input, got, tc.want)
		}
	}
	got := rejectedArguments(`[{"expected":"number","path":["` + strings.Repeat("a", 215) + `\u202eextra"]}]`)
	if len(got) > 240 || !strings.HasSuffix(got, "a...") {
		t.Errorf("clipped escape: %q", got)
	}
}

func TestRejectedArgumentLimits(t *testing.T) {
	for _, depth := range []int{128, 129} {
		extra := strings.Repeat("[", depth-2) + strings.Repeat("]", depth-2)
		got := rejectedArguments(`[{"expected":"number","path":["limit"],"extra":` + extra + `}]`)
		if strings.Contains(got, "limit must be a number") != (depth == 128) {
			t.Errorf("depth %d: %q", depth, got)
		}
	}
	token := "ghp_" + strings.Repeat("a", 36)
	got := rejectedArguments(`validating /properties/` + token + `: has type "string", want number, see ` + token)
	if got != "arguments rejected: [redacted] is a string, the schema wants a number" {
		t.Errorf("unexpected diagnostic %q", got)
	}
}
