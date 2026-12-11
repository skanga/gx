package webfetch

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCacheUsesSubmittedURL(t *testing.T) {
	var cache Cache
	requests := 0
	fetch := func(ctx context.Context, u *url.URL) (*Response, error) {
		requests++
		return &Response{URL: u, Status: 200, ContentType: "text/html", Body: []byte("<p>hello</p>")}, nil
	}
	for i, tc := range []struct {
		url string
		hit bool
	}{
		{"http://Example.com", false}, {"http://Example.com", true}, {"https://example.com/", false},
	} {
		target, err := ParseArguments(fmt.Sprintf(`{"url":%q}`, tc.url))
		if err != nil {
			t.Fatal(err)
		}
		result, err := cache.run(context.Background(), target, nil, Events{}, "", fetch)
		if err != nil || !strings.Contains(result, fmt.Sprintf("<cache_hit>%t</cache_hit>", tc.hit)) || !strings.Contains(result, "<content>\nhello\n\n</content>") {
			t.Fatalf("call %d: %q %v", i, result, err)
		}
	}
	if requests != 2 {
		t.Fatalf("fetch count %d", requests)
	}
}

func TestCacheExpiryAndEviction(t *testing.T) {
	var cache Cache
	now := time.Now()
	value := converted{content: "hello"}
	for i := 0; i < 1024; i++ {
		cache.store(strconv.Itoa(i), value, now)
	}
	if _, ok := cache.lookup("0", now); !ok {
		t.Fatal("missing initial entry")
	}
	cache.store("new", value, now)
	if _, ok := cache.lookup("1", now); ok {
		t.Fatal("least recently used entry survived")
	}
	if _, ok := cache.lookup("0", now.Add(15*time.Minute-time.Nanosecond)); !ok {
		t.Fatal("premature expiry")
	}
	if _, ok := cache.lookup("0", now.Add(15*time.Minute)); ok {
		t.Fatal("lookup extended lifetime")
	}
	cache.store("replacement", value, now.Add(20*time.Minute))
	if len(cache.entries) != 1 || cache.contentBytes != 5 {
		t.Fatalf("entries %d bytes %d", len(cache.entries), cache.contentBytes)
	}
}
