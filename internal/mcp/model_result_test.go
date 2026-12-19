package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelStructuredCopies(t *testing.T) {
	for _, tc := range []struct {
		value, text string
		copy        bool
	}{
		{`{"a":1,"b":[true,null]}`, ` {"b":[true,null], "\u0061":1} `, true},
		{`[1,2]`, `[2,1]`, false},
		{`1e1`, `10`, false},
		{`9007199254740993`, `9007199254740992`, false},
		{`"�"`, `"\uD800"`, false},
		{`"\uD800"`, `"�"`, false},
		{`{"a":1}`, `{"a":1,"a":1}`, false},
		{`"🦊"`, `"\ud83e\udd8a"`, true},
		{`true`, `true trailing`, false},
		{`null`, `null`, false},
		{`[]`, strings.Repeat("[", 3000) + strings.Repeat("]", 3000), false},
	} {
		encoded, _ := json.Marshal(tc.text)
		copyItem := `{"type":"text","text":` + string(encoded) + `}`
		annotated := `{"type":"text","text":` + string(encoded) + `,"_meta":{}}`
		prefix := `{"server":"s","tool":"mcp_s_t","result":{"structuredContent":` + tc.value + `,"content":[`
		whole := prefix + copyItem + "," + annotated + `]}}`
		want := prefix + annotated + `]}}`
		got, ok := ModelResultWithoutCopies(whole, uint64(len(want)))
		if ok != tc.copy || ok && got != want {
			t.Errorf("%s: reduced=%v, got %q", tc.value, ok, got)
		}
		if _, ok = ModelResultWithoutCopies(whole, uint64(len(want)-1)); ok {
			t.Fatalf("over-budget result reduced for %s", tc.value)
		}
		failed := strings.Replace(whole, `"structuredContent":`, `"isError":true,"structuredContent":`, 1)
		if _, ok = ModelResultWithoutCopies(failed, 65536); ok {
			t.Fatal("lost an error's text")
		}
	}
}

func TestModelStructuredCopyPreservesMixedContentAtCap(t *testing.T) {
	const prefix = `{"server":"s","tool":"t","result":{"structuredContent":{"id":1},"content":[`
	const duplicate = `{"type":"text","text":"{\"id\":1}"}`
	const kept = `{"type":"text","text":"<a>&b"},{"type":"image","data":"YQ==","mimeType":"image/png"}`
	whole := prefix + duplicate + "," + kept + "," + duplicate + "]}}"
	want := prefix + kept + "]}}"
	if got, ok := ModelResultWithoutCopies(whole, uint64(len(want))); !ok || got != want {
		t.Fatalf("reduced=%v got %q", ok, got)
	}
	if _, ok := ModelResultWithoutCopies(whole, uint64(len(want)-1)); ok {
		t.Fatal("dropped copies from a truncated result")
	}
}
