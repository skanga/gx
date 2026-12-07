package mcp

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAddHTTPChecksForLogin(t *testing.T) {
	t.Setenv("GX_NO_OPEN_BROWSER", "1")
	const endpoint = "https://fixture.example/mcp"
	for _, test := range []struct {
		name     string
		args     []string
		status   int
		requests int
		message  string
	}{
		{"needs login", []string{"web", endpoint}, 401, 1, "Sign in with: gx mcp login web"},
		{"unavailable", []string{"web", endpoint}, 503, 1, "Couldn't check whether web needs a login"},
		{"no login", []string{"--no-login", "web", endpoint}, 401, 0, ""},
		{"project", []string{"--project", "web", endpoint}, 401, 0, ""},
		{"missing header", []string{"web", endpoint, "--header", "X-Key=${GX_MISSING_POST_ADD_SECRET}"}, 401, 0, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			storage, cwd := t.TempDir(), t.TempDir()
			calls := 0
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != "POST" || req.URL.String() != endpoint {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL)
				}
				return &http.Response{StatusCode: test.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			var output bytes.Buffer
			if err := Command(context.Background(), storage, cwd, append([]string{"add"}, test.args...), &output, &output); err != nil {
				t.Fatal(err)
			}
			if calls != test.requests || !strings.HasPrefix(output.String(), "Added web") || !strings.Contains(output.String(), test.message) {
				t.Fatalf("requests %d, output %q", calls, output.String())
			}
			t.Setenv("GX_MISSING_POST_ADD_SECRET", "available-after-add")
			servers, _, err := Inventory(storage, cwd)
			if err != nil || len(servers) != 1 || servers[0].Name != "web" {
				t.Fatalf("added server missing: %v", err)
			}
		})
	}
}
