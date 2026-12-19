package webfetch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"testing"

	"gx/internal/testutil"
)

// Simulate a connection cut short during TLS negotiation.
type truncatedTLSConn struct{ net.Conn }

func (truncatedTLSConn) Read([]byte) (int, error)    { return 0, io.ErrUnexpectedEOF }
func (truncatedTLSConn) Write(p []byte) (int, error) { return len(p), nil }

func TestFetchTransportDiagnostics(t *testing.T) {
	target, err := ParseArguments(`{"url":"https://example.com/docs?safe=ok&X-Amz-Signature=fixture-secret"}`)
	if err != nil {
		t.Fatal(err)
	}
	listener := testutil.NewPipeListener()
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.NotFoundHandler()}}
	server.StartTLS()
	defer server.Close()
	public := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}
	dnsError := func(err error) transport {
		return transport{lookup: func(context.Context, string, string) ([]netip.Addr, error) { return nil, err }}
	}
	for _, tc := range []struct {
		name, code string
		tr         transport
	}{
		{"unknown host", "UnknownHostName", dnsError(&net.DNSError{IsNotFound: true, Name: "example.com"})},
		{"name server failure", "NameServerFailure", dnsError(&net.DNSError{Err: "server misbehaving"})},
		{"deadline", "Timeout", dnsError(context.DeadlineExceeded)},
		{"canceled transport", "Canceled", dnsError(context.Canceled)},
		{"empty address list", "NoAddressReturned", dnsError(nil)},
		{"connection refused", "ConnectionRefused", transport{lookup: public, dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}}},
		{"truncated TLS", "TlsConnectionTruncated", transport{lookup: public, dial: func(context.Context, string, string) (net.Conn, error) {
			c, peer := net.Pipe()
			peer.Close()
			return truncatedTLSConn{c}, nil
		}}},
		{"certificate", "CertificateVerificationFailed", transport{lookup: public, dial: listener.Dial}},
		{"unknown read error", "ReadFailed", dnsError(fmt.Errorf("peer detail: %s", target.submitted))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (*Cache)(nil).run(context.Background(), target, nil, Events{}, "call", tc.tr.fetch)
			if err == nil {
				t.Fatal("expected tool failure")
			}
			var envelope struct {
				Error struct {
					Type, Message, Suggestion string
					Details                   map[string]string
				}
			}
			if json.Unmarshal([]byte(err.Error()), &envelope) != nil {
				t.Fatal(err)
			}
			e := envelope.Error
			if e.Type != "tool_execution_failed" || e.Message != "web_fetch transport failed" || !strings.Contains(e.Suggestion, "DNS, network, TLS, or HTTP") || len(e.Details) != 3 || e.Details["field"] != "url" || e.Details["url"] != "https://example.com/docs?safe=ok&X-Amz-Signature=[redacted]" || e.Details["error"] != tc.code || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatal(err)
			}
		})
	}
}

func TestFetchNonSuccessPreview(t *testing.T) {
	target, err := ParseArguments(`{"url":"https://example.com/docs"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body      []byte
		preview   string
		truncated bool
	}{
		{[]byte("missing page"), "missing page", false},
		{bytes.Repeat([]byte{'x'}, 5000), strings.Repeat("x", 4096), true},
		{[]byte{0, 'x'}, "binary or non-utf8 response omitted", false},
	} {
		_, err := (*Cache)(nil).run(context.Background(), target, nil, Events{}, "call", func(context.Context, *url.URL) (*Response, error) {
			return &Response{URL: target.url, Status: 404, Body: tc.body}, nil
		})
		if err == nil {
			t.Fatal("expected status failure")
		}
		var result struct {
			Error struct {
				Message string
				Details struct {
					Status    int
					Preview   string `json:"body_preview"`
					Truncated bool   `json:"body_truncated"`
				}
			}
		}
		if json.Unmarshal([]byte(err.Error()), &result) != nil || result.Error.Message != "web_fetch received non-success HTTP status" || result.Error.Details.Status != 404 || result.Error.Details.Preview != tc.preview || result.Error.Details.Truncated != tc.truncated {
			t.Fatal(err)
		}
	}
}
