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
