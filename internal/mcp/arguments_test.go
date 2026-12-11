package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRepairArguments(t *testing.T) {
	schema := json.RawMessage(`{"properties":{"n":{"type":"number"},"i":{"type":"integer"},"b":{"type":"boolean"},"a":{"type":"array"},"o":{"type":"object"},"s":{"type":"string"},"either":{"type":["string","number"]}}}`)
	for _, tc := range []struct{ args, want string }{
		{`{ "b":"true", "n":"900719925474099312345.000", "i":"1.20e1", "s":"40","either":"40","a":" [1,2] ","o":"{\"z\":\"01\",\"a\":0}", "x":-1e12}`, `{"b":true,"n":900719925474099312345.000,"i":1.20e1,"s":"40","either":"40","a":[1,2],"o":{"z":"01","a":0},"x":-1e12}`},
		{`{ "n":" 40","i":"0.02","b":"TRUE","a":"[] []","o":"[]"}`, ""},
		{`{"n":"01","i":"1e-999999","b":" false","o":"{\"x\":1,\"x\":2}"}`, ""},
		{`{"b":"true","x":{"a":0,"a":1}}`, ""},
		{`{"n":"1e1000001","i":"-0e-999999"}`, `{"n":"1e1000001","i":-0e-999999}`},
		{`{"a":"[` + strings.Repeat("0,", 4095) + `0]","b":"true"}`, ""},
	} {
		want := tc.want
		if want == "" {
			want = tc.args
		}
		if got := RepairArguments(schema, tc.args); got != want {
			t.Fatalf("got %.200s, want %.200s", got, want)
		}
	}
}
