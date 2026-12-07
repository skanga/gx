package webfetch

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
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
		if location == "" || strings.IndexFunc(location, func(r rune) bool { return r <= 32 || r == 127 }) >= 0 {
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
			return nil, errors.New("web_fetch redirect changed port")
		}
		if strings.TrimPrefix(next.Hostname(), "www.") != strings.TrimPrefix(current.Hostname(), "www.") {
			return nil, &Redirect{next}
		}
		current = next
	}
	return nil, errors.New("web_fetch redirect limit exceeded")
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
		return nil, "", errors.New("web_fetch DNS returned no addresses")
	}
	for _, address := range addresses {
		if !publicIP(address) {
			return nil, "", errNonPublic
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
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	req.Header.Set("User-Agent", "gx (web_fetch; +https://github.com/skanga/gx)")
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 301, 302, 303, 307, 308:
		return nil, resp.Header.Get("Location"), nil
	}
	body, err := readBounded(resp.Body)
	if err != nil {
		return nil, "", err
	}
	enc := resp.Header.Values("Content-Encoding")
	if len(enc) > 1 {
		return nil, "", errors.New("web_fetch received multiple content encodings")
	}
	coding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if coding != "" && coding != "identity" {
		if resp.StatusCode/100 != 2 {
			return nil, "", fmt.Errorf("web_fetch received an encoded HTTP %d response", resp.StatusCode)
		}
		var reader io.ReadCloser
		switch coding {
		case "gzip":
			reader, err = gzip.NewReader(bytes.NewReader(body))
		case "deflate":
			reader, err = zlib.NewReader(bytes.NewReader(body))
		default:
			return nil, "", errors.New("web_fetch received an unsupported content encoding")
		}
		if err != nil {
			return nil, "", err
		}
		defer reader.Close()
		body, err = readBounded(reader)
		if err != nil {
			return nil, "", err
		}
	}
	return &Response{u, resp.StatusCode, resp.Header.Get("Content-Type"), body}, "", nil
}

func readBounded(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBodyBytes+1))
	if len(b) > maxBodyBytes {
		return nil, errors.New("web_fetch response body exceeds 10 MiB")
	}
	return b, err
}
