package gateway

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHTTPDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{403, `{"error":{"code":"RestrictedProvidersError","message":"Restricted.","provider":"wafer"}}`, "API access denied · HTTP 403 · Provider: wafer · RestrictedProvidersError: Restricted."},
		{403, `{"error":{"message":"","param":{"name":"RestrictedProvidersError","message":"Providers considered: wafer, backup. Contact support."}}}`, "API access denied · HTTP 403 · Provider: wafer, backup · RestrictedProvidersError: Providers considered: wafer, backup. Contact support."},
		{401, `{"error":{"code":"api_key_required","message":"Set AI_GATEWAY_API_KEY to use this endpoint."}}`, "API access denied · HTTP 401 · api_key_required: Set AI_GATEWAY_API_KEY to use this endpoint."},
		{402, `{"error":{"type":"quota_for_entity_exceeded","message":"User budget exceeded."}}`, "API request failed · HTTP 402 · quota_for_entity_exceeded: User budget exceeded."},
		{503, `API_KEY=abcdefghijklmnop`, "HTTP 503: API_KEY=[redacted]"},
		{403, `{"data":{"secret":"private"}}`, "HTTP 403"},
		{403, `{"error":{"message":"Providers considered: dotted.secret. Retry."}}`, "API access denied · HTTP 403 · Provider: [redacted] · Providers considered: [redacted]. Retry."},
	} {
		got, pass := HTTPDiagnostic(tc.status, []byte(tc.body), "dotted.secret")
		if pass || got != tc.want {
			t.Errorf("got %q pass=%v, want %q", got, pass, tc.want)
		}
	}
}

func TestHTTPDiagnosticPassAndBounds(t *testing.T) {
	raw := []byte(`{"error":{"param":{"message":"Requires an active Vercel Token Pass."}}}`)
	for _, status := range []int{400, 401, 402, 403, 429} {
		got, missing := HTTPDiagnostic(status, raw, "")
		if missing != (status == 403) || strings.Contains(got, "gx teams or /login") != missing {
			t.Fatal(status, got, missing)
		}
	}
	got, _ := HTTPDiagnostic(403, []byte(`{"error":{"message":"\u001b]8;;\nTOKEN=private `+strings.Repeat("雪", 500)+`"}}`), "")
	if len(got) > 1024 || !utf8.ValidString(got) || strings.ContainsAny(got, "\x1b\n") || strings.Contains(got, "private") || !strings.HasSuffix(got, "...") {
		t.Fatal(got)
	}
}
