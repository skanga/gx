package provider

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestGatewayPickerBackoffAndPrivateCatalogInvalidation(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "first-team")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	var status, calls atomic.Int32
	status.Store(200)
	server := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(int(status.Load()))
		if status.Load() == 200 {
			w.Write([]byte(`{"data":[{"id":"private/example"}]}`))
		}
	}))
	original := http.DefaultTransport
	http.DefaultTransport = server.Transport
	defer func() { http.DefaultTransport = original }()
	c := &Client{Protocol: "gateway"}
	load := func(want bool) {
		t.Helper()
		rows, err := c.PickerModels(context.Background())
		if want && (err != nil || len(rows) != 1 || rows[0].ID != "private/example") || !want && (err == nil || len(rows) != 0) {
			t.Fatalf("want retained=%t, rows=%v err=%v", want, rows, err)
		}
	}
	load(true)
	status.Store(503)
	for _, delay := range []time.Duration{5, 10, 20, 40, 80, 160, 300, 300} {
		load(true)
		snapshot := *c.gatewayPickerCatalog.Load()
		if snapshot.backoff != delay*time.Second {
			t.Fatalf("retry delay = %s", snapshot.backoff)
		}
		before := calls.Load()
		load(true)
		if calls.Load() != before {
			t.Fatal("fetch during backoff")
		}
		snapshot.retryAt = time.Now().Add(-time.Second)
		c.gatewayPickerCatalog.Store(&snapshot)
	}
	t.Setenv("AI_GATEWAY_API_KEY", "other-team")
	load(false)
	t.Setenv("AI_GATEWAY_API_KEY", "first-team")
	status.Store(403)
	load(false)
	status.Store(503)
	load(false)
	cold := c.gatewayPickerCatalog.Load()
	if cold == nil || len(cold.catalog.Entries) != 0 || cold.failure == nil {
		t.Fatal("expected only a scheduled retry after rejection")
	}
	when, notice := c.PickerRetry()
	if when.IsZero() || notice == "" {
		t.Fatal("cold failure has no visible retry")
	}
	before := calls.Load()
	load(false)
	if calls.Load() != before {
		t.Fatal("cold catalog was fetched during backoff")
	}
	expired := *cold
	expired.retryAt = time.Now().Add(-time.Second)
	c.gatewayPickerCatalog.Store(&expired)
	status.Store(501)
	load(false)
	if when, _ := c.PickerRetry(); !when.IsZero() {
		t.Fatal("permanent failure kept retrying")
	}
}
