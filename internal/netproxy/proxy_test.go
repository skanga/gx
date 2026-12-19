package netproxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

type variables map[string]string

func (v variables) get(key string) string { return v[key] }

func check(t *testing.T, s Settings, target, want string) {
	t.Helper()
	req, err := http.NewRequest("GET", target, nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := s.Proxy(req)
	got := ""
	if proxy != nil {
		got = proxy.Host
	}
	if err != nil || got != want {
		t.Errorf("%s: proxy %q, want %q, error %v", target, got, want, err)
	}
}

func TestPriority(t *testing.T) {
	env := variables{"https_proxy": " lower.test:2 ", "HTTPS_PROXY": "upper.test:1", "all_proxy": "http://all.test:3", "ALL_PROXY": "unused.test:4"}
	s, w := Read(env.get)
	if w != "" {
		t.Fatal(w)
	}
	check(t, s, "https://example.org", "lower.test:2")
	check(t, s, "http://example.org", "all.test:3")
	env["https_proxy"] = " \t"
	s, _ = Read(env.get)
	check(t, s, "https://example.org", "upper.test:1")
	env["HTTPS_PROXY"] = "socks5://user:secret@socks.test:1080"
	s, w = Read(env.get)
	if !strings.HasPrefix(w, "HTTPS_PROXY names a socks5 proxy") || strings.Contains(w, "secret") || strings.Contains(w, "socks.test") {
		t.Fatal(w)
	}
	check(t, s, "https://example.org", "")
	check(t, s, "http://example.org", "all.test:3")
}

func TestInvalid(t *testing.T) {
	for _, raw := range []string{"http://", "http://proxy.test:+80/?q=://[", "http://proxy.test:8_0/://[", "http://user:secret@proxy.test:65536", "http://[bad]:80", "http://" + strings.Repeat("u", 256) + ":p@host", "http://host/" + strings.Repeat("x", 2048)} {
		s, w := Read(variables{"ALL_PROXY": raw}.get)
		if w != "ALL_PROXY is not a valid proxy URL, so gx connects directly." {
			t.Errorf("unexpected diagnostic %q", w)
		}
		check(t, s, "http://example.org", "")
		check(t, s, "https://example.org", "")
	}
	for _, raw := range []string{"user:secret@proxy.test", "http://" + strings.Repeat("u", 255) + ":p@proxy.test"} {
		s, w := Read(variables{"ALL_PROXY": raw}.get)
		if w != "" {
			t.Fatal(w)
		}
		check(t, s, "https://example.org", "proxy.test")
	}
}

func TestBypass(t *testing.T) {
	env := variables{"ALL_PROXY": "proxy:3128", "NO_PROXY": "example.com, .corp.test,10.0.0.0/8,proxy.test:8080"}
	s, _ := Read(env.get)
	for _, host := range []string{"localhost", "LocalHost", "127.255.0.9", "[::1]", "example.com", "a.EXAMPLE.com", "corp.test", "api.corp.test"} {
		check(t, s, "https://"+host, "")
	}
	for _, host := range []string{"localhost.example.org", "128.0.0.1", "127.0.0", "notexample.com", "example.com.evil", "10.1.2.3", "proxy.test:8080"} {
		check(t, s, "http://"+host, "proxy:3128")
	}
	env["no_proxy"] = "*"
	s, _ = Read(env.get)
	check(t, s, "http://anywhere.test", "")
	env["no_proxy"] = "ok.test," + strings.Repeat(" ", 4096-len("ok.test,corp.ex")) + "corp.example.com"
	s, _ = Read(env.get)
	check(t, s, "https://ok.test", "")
	check(t, s, "https://corp.ex", "proxy:3128")
	check(t, s, "https://corp.example.com", "proxy:3128")
}

func TestProxyWire(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			s, w := Read(variables{"ALL_PROXY": "http://u%40x:p%3A@proxy.test:8080"}.get)
			if w != "" {
				t.Fatal(w)
			}
			client, peer := net.Pipe()
			defer peer.Close()
			defer client.Close()
			peer.SetDeadline(time.Now().Add(5 * time.Second))
			tr := &http.Transport{Proxy: s.Proxy, DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
				if addr != "proxy.test:8080" {
					return nil, fmt.Errorf("unexpected destination %q", addr)
				}
				return client, nil
			}}
			defer tr.CloseIdleConnections()
			req, _ := http.NewRequest("GET", scheme+"://service.test/path", nil)
			req.Header.Set("Authorization", "Bearer origin")
			done := make(chan error, 1)
			go func() {
				resp, err := tr.RoundTrip(req)
				if resp != nil {
					resp.Body.Close()
				}
				done <- err
			}()
			reader := bufio.NewReader(peer)
			got, err := http.ReadRequest(reader)
			if err != nil {
				t.Fatal(err)
			}
			if got.Header.Get("Proxy-Authorization") != "Basic dUB4OnA6" {
				t.Error("incorrect decoded proxy credentials")
			}
			if scheme == "https" {
				if got.Method != "CONNECT" || got.RequestURI != "service.test:443" || got.Header.Get("Authorization") != "" {
					t.Fatal("incorrect tunnel request")
				}
				io.WriteString(peer, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
				if <-done == nil {
					t.Fatal("accepted refused CONNECT")
				}
			} else {
				if got.Method != "GET" || got.RequestURI != "http://service.test/path" {
					t.Fatal(got.RequestURI)
				}
				io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestCGIProxy(t *testing.T) {
	s, _ := Read(variables{"REQUEST_METHOD": "GET", "HTTP_PROXY": "http://proxy.test:80"}.get)
	req, _ := http.NewRequest("GET", "http://example.test", nil)
	if p, err := s.Proxy(req); p != nil || err == nil {
		t.Fatal("accepted HTTP_PROXY from CGI")
	}
}
