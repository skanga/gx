package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnreadableCredentialStore(t *testing.T) {
	ctx := context.Background()
	storage, cwd := t.TempDir(), t.TempDir()
	const endpoint = "https://fixture.example/mcp"
	if err := Command(ctx, storage, cwd, []string{"add", "--no-login", "web", endpoint}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(storage, "mcp-credentials")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "credentials-v3.json")
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	requests := 0
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.URL.String() != endpoint {
			return nil, fmt.Errorf("unexpected request to %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 401, Header: make(http.Header), Body: http.NoBody}, nil
	})
	for _, raw := range []string{`{"version":3,"servers":[]}`, `{"version":2`, `{"version":2,"servers":[{}]}`} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		r := Runtime{Completions: new(CompletionStatuses)}
		var out bytes.Buffer
		run := func(args ...string) error {
			out.Reset()
			return r.Command(ctx, storage, cwd, args, &out, io.Discard)
		}
		if err := run("list", "--json"); err != nil {
			t.Fatal(err)
		}
		if err := run("show", "web", "--json"); !errors.Is(err, ErrReported) {
			t.Fatal(err)
		}
		var details ServerDetails
		if err := json.Unmarshal(out.Bytes(), &details); err != nil || details.Status != "failed" || details.Error == nil || !strings.Contains(*details.Error, file) || !strings.Contains(*details.Error, "newer gx") || len(details.Tools) != 0 {
			t.Fatal(out.String(), err)
		}
		if err := run("show", "web"); !errors.Is(err, ErrReported) || strings.Contains(out.String(), "gx mcp login") || !strings.Contains(out.String(), *details.Error) {
			t.Fatal(out.String(), err)
		}
		results, err := r.Search("", "web")
		if err != nil || results.Authentication != nil {
			t.Fatal(results, err)
		}
		before := requests
		for _, verb := range []string{"login", "logout"} {
			err := run(verb, "web")
			if !errors.Is(err, badStore) || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "try again") {
				t.Fatal(err)
			}
		}
		remaining, err := os.ReadFile(file)
		if err != nil || string(remaining) != raw || requests != before {
			t.Fatal("sign-in command contacted server or changed unreadable file", err)
		}
		if err := os.WriteFile(file, []byte(`{"version":2,"servers":[]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := run("show", "web"); !errors.Is(err, ErrReported) || !strings.Contains(out.String(), "needs login") {
			t.Fatal(out.String(), err)
		}
		r.Close()
	}
}

func TestAnonymousDiscoveryWithUnreadableStore(t *testing.T) {
	ctx := context.Background()
	const url = "https://fixture.example/mcp"
	grant := `{"access":"fixture","method":"none","resource":"https://fixture.example/mcp","client_id":"test","token_endpoint":"https://fixture.example/token"}`
	for _, repair := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair-%v", repair), func(t *testing.T) {
			storage, cwd := t.TempDir(), t.TempDir()
			if err := Command(ctx, storage, cwd, []string{"add", "--no-login", "web", url}, io.Discard, io.Discard); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(storage, "mcp-credentials")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "credentials-v3.json")
			if err := os.WriteFile(file, []byte("damaged"), 0600); err != nil {
				t.Fatal(err)
			}
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			calls := 0
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 && req.Header.Get("Authorization") != "" {
					return nil, errors.New("first request wasn't anonymous")
				}
				if repair && calls == 1 {
					raw, err := json.Marshal(map[string]any{"version": 2, "servers": []credentialEntry{{Name: "web", URL: url, Credential: &grant}}})
					if err != nil {
						return nil, err
					}
					if err = os.WriteFile(file, raw, 0600); err != nil {
						return nil, err
					}
					return &http.Response{StatusCode: 401, Body: http.NoBody}, nil
				}
				if repair && req.Header.Get("Authorization") != "Bearer fixture" {
					return nil, errors.New("missing restored grant")
				}
				raw := `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{}}}`
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(raw))}, nil
			})
			var out bytes.Buffer
			if err := Command(ctx, storage, cwd, []string{"show", "web"}, &out, io.Discard); err != nil || !strings.Contains(out.String(), "status     ready") {
				t.Fatal(err, out.String())
			}
			want := 1
			if repair {
				want++
			}
			if calls != want {
				t.Fatalf("got %d requests, want %d", calls, want)
			}
		})
	}
}
