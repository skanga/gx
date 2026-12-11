package provider

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestChildModelCatalogResolution(t *testing.T) {
	ids := []string{"alpha-mini", "lab/alpha", "alpha-large", "alpha-fast", "alpha-slow", "alpha-tiny"}
	for _, tc := range []struct{ query, id, code string }{
		{"ALPHA-MINI", "alpha-mini", ""},
		{"large", "alpha-large", ""},
		{"alpha", "", "ambiguous_model"},
		{"mini alpha", "", "unknown_model"},
		{"xyz", "", "unknown_model"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			id, code, detail := matchChildModel(ids, tc.query)
			if id != tc.id || code != tc.code {
				t.Fatalf("got id %q, code %q, detail %q", id, code, detail)
			}
			if tc.query == "alpha" && strings.Contains(detail, "alpha-tiny") {
				t.Fatal("listed more than four suggestions")
			}
			if tc.query == "mini alpha" && !strings.Contains(detail, "alpha-mini") {
				t.Fatal("missing closest model suggestion")
			}
		})
	}
}

func TestResolveChildModelUsesAvailableAuthoritativeCatalog(t *testing.T) {
	lookups := 0
	client := &Client{Protocol: "codex", BaseURL: "http://fixture", APIKey: "fixture", HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups++
		if lookups == 1 {
			http.Error(w, "offline", 503)
			return
		}
		io.WriteString(w, `{"models":[{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true,"supported_reasoning_levels":[{"effort":"low"}]}]}`)
	}))}
	for _, tc := range []struct {
		protocol, want string
		calls          int
	}{
		{"chat", "luna", 0}, {"codex", "luna", 1}, {"codex", "gpt-5.6-luna", 2}, {"codex", "gpt-5.6-luna", 2},
	} {
		client.Protocol = tc.protocol
		id, code, detail := client.ResolveChildModel(context.Background(), "luna")
		if id != tc.want || code != "" || lookups != tc.calls {
			t.Fatalf("%s: id %q code %q lookups %d detail %q", tc.protocol, id, code, lookups, detail)
		}
	}
}
