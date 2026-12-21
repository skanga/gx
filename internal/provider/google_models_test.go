package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

type googleTransport func(*http.Request) (*http.Response, error)

func (f googleTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestGoogleCatalogPages(t *testing.T) {
	calls := 0
	c := Client{Protocol: "google", APIKey: "fixture", HTTP: &http.Client{Transport: googleTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "generativelanguage.googleapis.com" || r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "fixture" || r.Header.Get("Authorization") != "" || r.URL.Query().Get("pageSize") != "1000" {
			t.Fatalf("unexpected request %v", r.URL)
		}
		names := []string{"new-model", "some-image", "bad/name", "gemini-2.5-old", "gemini-4-carbon"}
		token := "a +/+"
		if calls == 2 {
			if r.URL.Query().Get("pageToken") != token {
				t.Fatal("page token changed")
			}
			names = []string{"gemini-4-neon", "new-model"}
			token = ""
		}
		var items []string
		for _, name := range names {
			items = append(items, fmt.Sprintf(`{"name":"models/%s","inputTokenLimit":4096,"supportedGenerationMethods":["generateContent"]}`, name))
		}
		body := fmt.Sprintf(`{"models":[%s],"nextPageToken":%q}`, strings.Join(items, ","), token)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	rows, err := c.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if calls != 2 || !reflect.DeepEqual(ids, []string{"gemini-4-neon", "gemini-4-carbon", "new-model"}) {
		t.Fatalf("calls=%d models=%v", calls, ids)
	}
	if *rows[2].ImageInput || rows[2].ContextWindow != 4096 || !*rows[1].ImageInput || rows[1].ContextWindow != 1048576 {
		t.Fatal("incorrect model capabilities")
	}
}
func TestGoogleCatalogFallback(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	calls := 0
	c := Client{Protocol: "google", HTTP: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("offline") })}}
	for _, key := range []string{"", "fixture"} {
		c.APIKey = key
		rows, err := c.Models(context.Background())
		if err != nil || len(rows) != 4 || rows[0].ID != "gemini-4-neon" {
			t.Fatalf("got %v %v", rows, err)
		}
	}
	if calls != 1 {
		t.Fatalf("sent %d requests", calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Models(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
