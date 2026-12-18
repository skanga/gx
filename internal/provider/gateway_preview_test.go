package provider

import (
	"context"
	"strings"
	"testing"

	"gx/internal/debugtrace"
)

func TestGatewayPreviewShape(t *testing.T) {
	for _, tc := range []struct{ wire, kind, want string }{
		{`{"type":"tool-call","input":{"secret":"é","args":{"private":1},"a":[2,3]}}`, "tool-call", "<object_fields=2 values=[<string_bytes=9>,<object_fields=3 values=[<string_bytes=2>,<object_fields=1>,<array_len=2>]>]>"},
		{`{"a":null,"b":true,"c":1e900,"d":[],"e":{},"f":"", "type":"finish"}`, "finish", "<object_fields=7 values=[<null>,<bool>,<number>,<array_len=0>,<object_fields=0>,<string_bytes=0>,...]>"},
		{`{"type":"private"}`, "unknown", "<object_fields=1 values=[<string_bytes=7>]>"},
		{`{"type":false}`, "invalid", "<object_fields=1 values=[<bool>]>"},
		{`["private"]`, "invalid", "<array_len=1>"},
	} {
		kind, shape := gatewayEventPreview(tc.wire)
		if kind != tc.kind || shape != tc.want {
			t.Fatal(kind, shape)
		}
	}
}

func TestGatewayTraceHidesStreamPayload(t *testing.T) {
	var out strings.Builder
	ctx := debugtrace.WithContext(context.Background(), debugtrace.Trace{Out: &out})
	read := func(frames ...string) error {
		_, err := readGatewaySearchReply(ctx, strings.NewReader(events(frames...)), nil, "fixture", "", "")
		return err
	}
	if err := read(`{"type":"private-name","private-key":42}`, `{"type":"text-delta","delta":"private-text"}`, `{"type":"finish","finishReason":{"unified":"stop"}}`); err != nil {
		t.Fatal(err)
	}
	if err := read(`{"private":`); err == nil {
		t.Fatal("accepted malformed event")
	}
	trace := out.String()
	for _, want := range []string{"event type=unknown bytes=", "event type=text-delta bytes=", "event type=finish bytes=", "preview=<object_fields=2 values=[<string_bytes=10>,<string_bytes=12>]>", "event type=invalid bytes=11 preview=<invalid-json>"} {
		if !strings.Contains(trace, want) || strings.Contains(trace, "private") {
			t.Fatal(trace)
		}
	}
}
