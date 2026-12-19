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
		if got := r.Header.Get("Accept-Encoding"); got != "gzip, deflate, zstd" {
			t.Error(got)
		}
		switch r.URL.Path {
		case "/empty-mime":
			w.Header().Set("Content-Type", "")
			_, _ = w.Write([]byte("text file"))
		case "/missing-location":
			w.WriteHeader(http.StatusFound)
		case "/empty-location":
			w.Header().Set("Location", "")
			w.WriteHeader(http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/scope", "/host-space", "/missing-host", "/scheme", "/port":
			w.Header().Set("Location", map[string]string{
				"/scope":        "https://[2606:4700:4700::1111%25en0]/",
				"/host-space":   "https://exa mple.com/",
				"/missing-host": "https:///next",
				"/scheme":       "HTTPS://example.com/next",
				"/port":         "https://example.com:8443/docs",
			}[r.URL.Path])
			w.WriteHeader(http.StatusFound)
		case "/credentials":
			http.Redirect(w, r, "https://user:fixture@example.com/docs", http.StatusFound)
		case "/zstd":
			w.Header().Set("Content-Encoding", "zstd")
			_, _ = w.Write([]byte("\x28\xb5\x2f\xfd\x04\x58\x29\x00\x00hello\xa3\x6d\x9f\x88"))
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
	u.Path = "/zstd"
	resp, err = tr.fetch(context.Background(), u)
	if err != nil || string(resp.Body) != "hello" {
		t.Fatal(resp, err)
	}
	for _, tc := range []struct{ path, code string }{
		{"/scope", "ScopeIdRejected"}, {"/host-space", "MalformedLocation"}, {"/missing-host", "MalformedLocation"},
		{"/scheme", "UnsupportedScheme"}, {"/port", "PortChanged"},
		{"/missing-location", "MissingRedirectLocation"}, {"/empty-location", "MalformedLocation"}, {"/loop", "RedirectLimitExceeded"}, {"/credentials", "CredentialedUrl"},
	} {
		u.Path = tc.path
		before := lookups
		_, err := tr.fetch(context.Background(), u)
		if tc.path != "/loop" && lookups != before+1 {
			t.Errorf("%s: followed rejected redirect", tc.path)
		}
		if err == nil || transportErrorName(err) != tc.code {
			t.Errorf("%s: %v", tc.path, err)
		}
	}
	u.Path = "/empty-mime"
	resp, err = tr.fetch(context.Background(), u)
	if err != nil || convert(resp).kind != "binary" {
		t.Fatalf("explicit empty MIME: %v %v", resp, err)
	}

}

func TestRejectMixedDNSBeforeDial(t *testing.T) {
	tr := transport{lookup: func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("127.0.0.1")}, nil
	}}
	u, _ := url.Parse("https://example.com")
	if _, err := tr.fetch(context.Background(), u); !errors.Is(err, transportCause("NonPublicDnsAnswer")) {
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
