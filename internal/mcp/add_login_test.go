package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func TestShowLoginChallenge(t *testing.T) {
	ctx := context.Background()
	storage, cwd := t.TempDir(), t.TempDir()
	if err := Command(ctx, storage, cwd, []string{"add", "--no-login", "web", "https://fixture.example/mcp"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	for _, tc := range []struct {
		status          int
		challenge, want string
	}{
		{401, "", "needs_login"}, {403, "Bearer", "needs_login"}, {403, "", "failed"},
	} {
		http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			h := make(http.Header)
			if tc.challenge != "" {
				h.Set("WWW-Authenticate", tc.challenge)
			}
			return &http.Response{StatusCode: tc.status, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		var out bytes.Buffer
		err := Command(ctx, storage, cwd, []string{"show", "web", "--json"}, &out, io.Discard)
		var details ServerDetails
		if !errors.Is(err, ErrReported) || json.Unmarshal(out.Bytes(), &details) != nil || details.Status != tc.want || tc.want == "needs_login" && details.Error != nil {
			t.Fatalf("status %d: %s (%v)", tc.status, out.String(), err)
		}
		out.Reset()
		err = Command(ctx, storage, cwd, []string{"show", "web"}, &out, io.Discard)
		if !errors.Is(err, ErrReported) || strings.Contains(out.String(), "gx mcp login web") != (tc.want == "needs_login") {
			t.Fatalf("status %d: %s (%v)", tc.status, out.String(), err)
		}
	}
}
