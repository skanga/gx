package webfetch

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"gx/internal/webfetch/zstd"
)

const maxBodyBytes = 10 << 20

type Response struct {
	URL         *url.URL
	Status      int
	ContentType string
	Body        []byte
}

// Redirect identifies a URL that needs its own domain approval.
type Redirect struct{ URL *url.URL }

func (*Redirect) Error() string { return "web_fetch redirect requires approval for another domain" }

type transport struct {
	lookup    func(context.Context, string, string) ([]netip.Addr, error)
	dial      func(context.Context, string, string) (net.Conn, error)
	tlsConfig *tls.Config
}

func Fetch(ctx context.Context, u *url.URL) (*Response, error) {
	t := transport{lookup: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{}).DialContext}
	return t.fetch(ctx, u)
}

func (t transport) fetch(ctx context.Context, u *url.URL) (*Response, error) {
	current, err := normalize(u.String())
	if err != nil {
		return nil, err
	}
	for hop := 0; hop <= 10; hop++ {
		hopCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		result, location, err := t.get(hopCtx, current)
		cancel()
		if err != nil {
			return nil, err
		}
		if result != nil {
			return result, nil
		}
		if strings.IndexFunc(location, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
			return nil, transportCause("ControlByte")
		}
		if strings.Contains(location, " ") {
			return nil, transportCause("RequestTargetWhitespace")
		}
		if location == "" {
			return nil, errMalformed
		}
		ref, err := url.Parse(location)
		if err != nil {
			return nil, errMalformed
		}
		next, err := normalize(current.ResolveReference(ref).String())
		if err != nil {
			return nil, err
		}
		if next.Port() != current.Port() {
			return nil, transportCause("PortChanged")
		}
		if strings.TrimPrefix(next.Hostname(), "www.") != strings.TrimPrefix(current.Hostname(), "www.") {
			return nil, &Redirect{next}
		}
		current = next
	}
	return nil, transportCause("RedirectLimitExceeded")
}

func (t transport) get(ctx context.Context, u *url.URL) (*Response, string, error) {
	ip, err := netip.ParseAddr(u.Hostname())
	addresses := []netip.Addr{ip}
	if err != nil {
		addresses, err = t.lookup(ctx, "ip", u.Hostname())
		if err != nil {
			return nil, "", err
		}
		for i, address := range addresses {
			addresses[i] = address.Unmap()
		}
	}
	if len(addresses) == 0 {
		return nil, "", transportCause("NoAddressReturned")
	}
	for _, address := range addresses {
		if !publicIP(address) {
			return nil, "", transportCause("NonPublicDnsAnswer")
		}
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	tr := &http.Transport{
		TLSClientConfig:        t.tlsConfig,
		MaxResponseHeaderBytes: 64 << 10,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		DialContext: func(dialCtx context.Context, network, _ string) (net.Conn, error) {
			var last error
			for _, address := range addresses {
				conn, err := t.dial(dialCtx, network, net.JoinHostPort(address.String(), port))
				if err == nil {
					return conn, nil
				}
				last = err
			}
			return nil, last
		},
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "text/markdown, text/html, */*")
	req.Header.Set("Accept-Encoding", "gzip, deflate, zstd")
	req.Header.Set("User-Agent", "gx (web_fetch; +https://github.com/skanga/gx)")
	// The same unexpected EOF after the handshake indicates an incomplete
	// HTTP message. Record the handshake outcome before classifying it.
	var truncatedHandshake atomic.Bool
	trace := &httptrace.ClientTrace{TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
		truncatedHandshake.Store(errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF))
	}}
	resp, err := tr.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, trace)))
	if err != nil {
		if truncatedHandshake.Load() && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
			return nil, "", transportCause("TlsConnectionTruncated")
		}
		return nil, "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 301, 302, 303, 307, 308:
		if resp.Header.Values("Location") == nil {
			return nil, "", transportCause("MissingRedirectLocation")
		}
		return nil, resp.Header.Get("Location"), nil
	}
	body, err := readBounded(resp.Body)
	if err != nil {
		return nil, "", err
	}
	body, err = decodeBody(resp.StatusCode, resp.Header.Values("Content-Encoding"), body)
	if err != nil {
		return nil, "", err
	}
	mime := resp.Header.Get("Content-Type")
	if mime == "" && resp.Header.Values("Content-Type") != nil {
		mime = "application/octet-stream"
	}
	return &Response{u, resp.StatusCode, mime, body}, "", nil
}

type encodingError struct {
	status   int
	encoding string
}

func (e *encodingError) Error() string { return "web_fetch received unsupported content encoding" }

var errBodyTooLarge = errors.New("web_fetch response body exceeds 10 MiB")

func decodeBody(status int, encodings []string, body []byte) ([]byte, error) {
	if len(encodings) == 0 {
		return body, nil
	}
	encoding := strings.TrimSpace(encodings[0])
	failure := &encodingError{status, encoding}
	if len(encodings) > 1 {
		return nil, failure
	}
	if strings.EqualFold(encoding, "identity") {
		return body, nil
	}
	if status/100 != 2 {
		return nil, failure
	}
	input := bytes.NewReader(body)
	var reader io.Reader
	switch strings.ToLower(encoding) {
	case "zstd":
		reader = zstd.NewReader(input)
	case "gzip", "deflate":
		var closer io.ReadCloser
		var err error
		if strings.EqualFold(encoding, "gzip") {
			closer, err = gzip.NewReader(input)
		} else {
			closer, err = zlib.NewReader(input)
		}
		if err != nil {
			return nil, failure
		}
		defer closer.Close()
		reader = closer
	default:
		return nil, failure
	}
	decoded, err := readBounded(reader)
	if err != nil && !errors.Is(err, errBodyTooLarge) {
		return nil, failure
	}
	return decoded, err
}

func readBounded(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBodyBytes+1))
	if len(b) > maxBodyBytes {
		return nil, errBodyTooLarge
	}
	return b, err
}
