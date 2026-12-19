package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEditorCatalogRetryAndCredentialChange(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var catalog EditorCatalog
	defer func() { cancel(); catalog.Wait() }()
	release := make(chan struct{})
	var requests atomic.Int32
	client := func(key string) *Client {
		transport := googleTransport(func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-release:
			}
			body := `{"data":[{"id":"openai/` + key + `","context_window":4096}]}`
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		return &Client{Protocol: "gateway", HostCredentials: true, APIKey: key, HTTP: &http.Client{Transport: transport}}
	}
	catalog.Start(ctx, client("first"))
	wait, stop := context.WithCancel(ctx)
	stop()
	if _, err := catalog.Models(wait, client("first")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	for _, key := range []string{"first", "second", "first"} {
		c := client(key)
		rows, err := catalog.Models(ctx, c)
		if err != nil || len(rows) != 1 || rows[0].ID != "openai/"+key || c.ContextWindowFor(rows[0].ID) != 4096 {
			t.Fatal(key, rows, err)
		}
	}
	if requests.Load() != 2 {
		t.Fatal(requests.Load())
	}
}

func TestEditorCatalogConnectionDeadline(t *testing.T) {
	for _, connected := range []bool{false, true} {
		transport := googleTransport(func(r *http.Request) (*http.Response, error) {
			if connected {
				trace := httptrace.ContextClientTrace(r.Context())
				trace.GotConn(httptrace.GotConnInfo{})
			}
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(120 * time.Millisecond):
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"openai/late"}]}`))}, nil
		})
		c := &Client{Protocol: "gateway", HostCredentials: true, APIKey: "test", HTTP: &http.Client{Transport: transport}}
		rows, err := c.loadEditorModels(context.Background(), 40*time.Millisecond)
		if connected {
			if err != nil || len(rows) != 1 || rows[0].ID != "openai/late" {
				t.Fatal(rows, err)
			}
		} else if !errors.Is(err, context.DeadlineExceeded) || len(rows) != 0 {
			t.Fatal(rows, err)
		}
	}
}
