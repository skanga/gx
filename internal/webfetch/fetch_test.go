package webfetch

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"gx/internal/testutil"
)

func TestPinnedHTTPSRedirects(t *testing.T) {
	listener := testutil.NewPipeListener()
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" {
			t.Errorf("host=%q SNI=%q", r.Host, r.TLS.ServerName)
		}
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "/next", 302)
		case "/other":
			http.Redirect(w, r, "https://other.org/path", 301)
		case "/next":
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			_, _ = z.Write([]byte("hello"))
			z.Close()
		}
	})}}
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	lookups := 0
	tr := transport{
		tlsConfig: &tls.Config{RootCAs: roots},
		lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			lookups++
			if host != "example.com" {
				t.Errorf("unexpected DNS lookup %s", host)
			}
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		},
		dial: func(ctx context.Context, network, target string) (net.Conn, error) {
			if target != "8.8.8.8:443" {
				t.Errorf("unexpected dial %s", target)
			}
			return listener.Dial(ctx, network, target)
		},
	}
	u, _ := url.Parse("https://example.com")
	resp, err := tr.fetch(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 200 || resp.URL.Path != "/next" || string(resp.Body) != "hello" || lookups != 2 {
		t.Fatalf("result=%+v lookups=%d", resp, lookups)
	}
	u.Path = "/other"
	_, err = tr.fetch(context.Background(), u)
	var redirect *Redirect
	if !errors.As(err, &redirect) || redirect.URL.String() != "https://other.org/path" || lookups != 3 {
		t.Fatalf("redirect=%v lookups=%d", err, lookups)
	}
}

func TestRejectMixedDNSBeforeDial(t *testing.T) {
	tr := transport{lookup: func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("127.0.0.1")}, nil
	}}
	u, _ := url.Parse("https://example.com")
	if _, err := tr.fetch(context.Background(), u); !errors.Is(err, errNonPublic) {
		t.Fatal(err)
	}
}

func TestCancellationDuringDNS(t *testing.T) {
	started := make(chan struct{})
	tr := transport{lookup: func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u, _ := url.Parse("https://example.com")
	done := make(chan error, 1)
	go func() { _, err := tr.fetch(ctx, u); done <- err }()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("DNS failed to cancel")
	}
}

// RunWithTransport runs the production fetch path against an in-process fixture.
var RunWithTransport = (*Cache).run
