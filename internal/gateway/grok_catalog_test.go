package gateway

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const grokInventoryFixture = `{"data":[{"api_backend":"chat"},{"model":"second","api_backend":"responses","context_window":42,"supports_reasoning_effort":true,"reasoning_efforts":[{"value":"high"}],"max_completion_tokens":5},{"model":"first","api_backend":"responses","context_window":20,"supports_reasoning_effort":false,"reasoning_efforts":[]}]}`

func TestGrokSubscriptionCatalog(t *testing.T) {
	path, s := savedGrokTestSession(t, "catalog-token", "account")
	expires := time.Now().Add(time.Hour).UnixMilli()
	s.Expires = &expires
	saveGrokFixture(t, path, s)
	t.Setenv("GX_HOME", filepath.Dir(path))
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	for _, status := range []int{200, 503} {
		calls := 0
		http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Header.Get("Authorization") != "Bearer catalog-token" {
				t.Fatal("missing catalog credential")
			}
			switch r.URL.String() {
			case grokModelsURL:
				if r.Header.Get("x-userid") != "account" || r.Header.Get("X-XAI-Token-Auth") != "xai-grok-cli" || r.Header.Get("x-grok-client-version") != "1.0.92" || r.Header.Get("x-grok-client-identifier") != "gx" {
					t.Fatal("wrong subscription headers")
				}
				return fakeGrokResponse(200, grokInventoryFixture), nil
			case grokModalitiesURL:
				for _, h := range []string{"x-userid", "X-XAI-Token-Auth", "x-grok-client-version", "x-grok-client-identifier"} {
					if r.Header.Get(h) != "" {
						t.Fatalf("metadata received %s", h)
					}
				}
				return fakeGrokResponse(status, `{"models":[{"id":"second","input_modalities":["image"]},{"id":"unlisted","input_modalities":["image"]}]}`), nil
			default:
				t.Fatalf("unexpected URL %s", r.URL)
				return nil, nil
			}
		})
		rows, err := FetchGrokCatalog(context.Background())
		if err != nil || calls != 2 || len(rows) != 2 || rows[0].ID != "second" || rows[1].ID != "first" || rows[0].Vision != (status == 200) || rows[1].Vision || !rows[0].Fast || rows[0].ContextWindow != 42 || rows[0].MaxTokens != 5 || !slices.Equal(rows[0].Efforts, []string{"high"}) {
			t.Fatalf("rows = %+v, calls = %d, err = %v", rows, calls, err)
		}
	}
}

func TestGrokCatalogDeadlineAndCancellation(t *testing.T) {
	path, session := savedGrokTestSession(t, "catalog-token", "account")
	expires := time.Now().Add(time.Hour).UnixMilli()
	session.Expires = &expires
	saveGrokFixture(t, path, session)
	t.Setenv("GX_HOME", filepath.Dir(path))
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	for _, tc := range []struct {
		name   string
		cancel bool
		want   CatalogError
	}{
		{"timeout", false, "TransportFailure"},
		{"cancel", true, "Cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
				if tc.cancel {
					cancel()
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			})
			if _, err := FetchGrokCatalog(ctx); err != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func TestMalformedGrokInventory(t *testing.T) {
	for _, body := range []string{
		strings.Replace(grokInventoryFixture, "second", strings.Repeat("x", 1025), 1),
		strings.Replace(grokInventoryFixture, "true", "false", 1),
		strings.Replace(grokInventoryFixture, "42", "1.5", 1),
		strings.Replace(grokInventoryFixture, `{"value":"high"}`, `{"value":"high"},{"value":"high"}`, 1),
		`{"data":[` + strings.Repeat(`{"api_backend":"chat"},`, 128) + `{}]}`,
	} {
		if _, err := parseGrokInventory([]byte(body)); err != CatalogError("MalformedResponse") {
			t.Fatalf("expected malformed catalog, got %v", err)
		}
	}
}

func TestGrokHostCatalogLeavesAuthToTransport(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		for _, key := range []string{"Authorization", "X-XAI-Token-Auth", "x-userid", "x-grok-client-version", "x-grok-client-identifier"} {
			if r.Header.Get(key) != "" {
				t.Errorf("host catalog sent %s", key)
			}
		}
		if r.URL.String() == grokModelsURL {
			return fakeGrokResponse(200, grokInventoryFixture), nil
		}
		return fakeGrokResponse(200, "{}"), nil
	})}
	rows, err := FetchHostGrokCatalog(context.Background(), client)
	if err != nil || len(rows) != 2 || calls != 2 {
		t.Fatal(rows, err, calls)
	}
}
