package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRetryMCPRevocationsAcrossServers(t *testing.T) {
	storage := t.TempDir()
	ctx := context.Background()
	q, err := openRevocations(ctx, storage)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"expired", "unusable", "live", "first", "second", "independent"} {
		v := revocation{Saved: time.Now().UnixMilli(), Server: "https://docs.example/mcp", Endpoint: "https://issuer.example/revoke", Token: name, Hint: "access_token", Client: "fixture", Method: "none"}
		switch name {
		case "expired":
			v.Saved = time.Now().Add(-31 * 24 * time.Hour).UnixMilli()
		case "unusable":
			v.Endpoint = "http://127.0.0.1/private"
		case "independent":
			v.Server = "https://other.example/mcp"
		}
		if !q.keep(v) {
			t.Fatal("could not seed revocation")
		}
	}
	q.close()
	dir := filepath.Join(storage, "mcp-credentials")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials-v3.json"), []byte(`{"version":2,"servers":[{"name":"other","url":"https://docs.example/mcp","credential":"{\"access\":\"live\"}"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	var mu sync.Mutex
	fail := true
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		token := req.FormValue("token")
		if req.URL.Host != "issuer.example" || req.FormValue("token_type_hint") != "access_token" {
			t.Error("unexpected destination or token type")
		}
		calls = append(calls, token)
		status := 204
		if fail && token == "first" {
			status = 503
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	RetrySignOuts(ctx, storage)
	if !slices.Equal(calls, []string{"first", "independent"}) {
		t.Fatalf("initial retry: %v", calls)
	}
	raw, err := os.ReadFile(filepath.Join(storage, revocationsFile))
	var doc revocationDocument
	if err != nil || json.Unmarshal(raw, &doc) != nil || len(doc.Entries) != 2 || doc.Entries[0].Token != "first" || doc.Entries[1].Token != "second" {
		t.Fatal("incorrect remaining records", err)
	}
	fail = false
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); RetrySignOuts(ctx, storage) }()
	}
	wg.Wait()
	if !slices.Equal(calls, []string{"first", "independent", "first", "second"}) {
		t.Fatalf("concurrent retries: %v", calls)
	}
	if _, err := os.Stat(filepath.Join(storage, revocationsFile)); !os.IsNotExist(err) {
		t.Fatal("confirmed sign-outs still present")
	}
}
