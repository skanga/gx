package gateway

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestOriginWarning(t *testing.T) {
	for _, tc := range []struct{ raw, shown, reason string }{
		{"https://user:pw@example.com/v1?q#f", "https://[redacted]@example.com/v1?[redacted]#[redacted]", "it is not an http:// address"},
		{"http://user:pw@[::1]", "http://[redacted]@[::1]", "it has a user name or password"},
		{"http://localhost/path", "http://localhost/path", "it has no port"},
		{"http://remote.example:80", "http://remote.example:80", "its host is not a loopback address"},
		{"http://localhost:+80", "http://localhost:+80", "it is not a valid URL"},
		{"http://localhost:80/\x7f", `http://localhost:80/\x7f`, "it is not a valid URL"},
		{"Svn+SSH.v-2://a?b@c#d@host/x?pw#pw", "Svn+SSH.v-2://[redacted]@host/x?[redacted]#[redacted]", "it is not an http:// address"},
		{strings.Repeat("a", 199) + "🌍", strings.Repeat("a", 199) + "…", "it is not a valid URL"},
	} {
		t.Setenv("GX_GATEWAY_BASE_URL", tc.raw)
		got := OriginWarning()
		if !strings.HasPrefix(got, "GX_GATEWAY_BASE_URL="+tc.shown+" is ignored: "+tc.reason+".") || !utf8.ValidString(got) {
			t.Errorf("%q: %q", tc.raw, got)
		}
	}
	for _, raw := range []string{"", " \t\r\n", "http://LOCALHOST:8080", "http://127.0.0.1:9/my%20path", "http://[::1]:80"} {
		t.Setenv("GX_GATEWAY_BASE_URL", raw)
		if got := OriginWarning(); got != "" {
			t.Error(got)
		}
	}
}
