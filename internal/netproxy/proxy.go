// Package netproxy resolves the CLI's proxy environment once at startup.
// net/http handles absolute-form requests, authentication, CONNECT and TLS.
package netproxy

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type Settings struct {
	plain, secure *url.URL
	direct        []string
	cgi           bool
}

// Read selects the first nonblank variable for each scheme. A rejected
// selection does not fall through to a less specific proxy.
func Read(getenv func(string) string) (Settings, string) {
	first := func(names ...string) (string, string) {
		for _, name := range names {
			if value := strings.Trim(getenv(name), " \t"); value != "" {
				return name, value
			}
		}
		return "", ""
	}
	var warning string
	route := func(lower, upper string) *url.URL {
		name, raw := first(lower, upper, "all_proxy", "ALL_PROXY")
		if raw == "" {
			return nil
		}
		proxy, scheme := parse(raw)
		if proxy == nil && warning == "" {
			if scheme != "" {
				warning = fmt.Sprintf("%s names a %s proxy, which gx does not support, so gx connects directly. Use an http:// proxy URL.", name, scheme)
			} else {
				warning = name + " is not a valid proxy URL, so gx connects directly."
			}
		}
		return proxy
	}
	var s Settings
	s.secure = route("https_proxy", "HTTPS_PROXY")
	s.plain = route("http_proxy", "HTTP_PROXY")
	s.cgi = getenv("REQUEST_METHOD") != ""
	_, list := first("no_proxy", "NO_PROXY")
	// A partial domain would add an unintended bypass.
	const limit = 4096
	if len(list) > limit {
		list = list[:max(0, strings.LastIndexByte(list[:limit+1], ','))]
	}
	for _, entry := range strings.Split(list, ",") {
		entry = strings.Trim(entry, " \t")
		if entry == "*" {
			s.plain, s.secure = nil, nil
			break
		}
		domain := strings.TrimLeft(entry, ".")
		if domain != "" && !strings.ContainsAny(domain, "/:") && domain != "*" {
			s.direct = append(s.direct, strings.ToLower(domain))
		}
	}
	return s, warning
}

// The second result is a scheme safe to display, never a URL or parse error.
func parse(raw string) (*url.URL, string) {
	const limit = 2048
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	if len(raw) > limit {
		return nil, ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return nil, ""
	}
	// An apparent scheme can be a user name if a password contains
	// "://". Do not include it in the diagnostic without a real separator.
	if !strings.HasPrefix(raw[len(u.Scheme):], "://") {
		return nil, ""
	}
	if u.Scheme != "http" {
		return nil, u.Scheme
	}
	host := u.Hostname()
	if host == "" || len(host) > 253 || strings.HasSuffix(u.Host, ":") {
		return nil, ""
	}
	if strings.HasPrefix(u.Host, "[") {
		if !strings.Contains(host, ":") || net.ParseIP(host) == nil {
			return nil, ""
		}
	} else if strings.ContainsAny(host, "[]:") {
		return nil, ""
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return nil, ""
		}
	}
	if u.User != nil {
		password, _ := u.User.Password()
		if len(u.User.Username()) > 255 || len(password) > 255 {
			return nil, ""
		}
	}
	return &url.URL{Scheme: "http", Host: u.Host, User: u.User}, ""
}

func (s Settings) Proxy(r *http.Request) (*url.URL, error) {
	proxy := s.plain
	switch r.URL.Scheme {
	case "https":
		proxy = s.secure
	case "http":
	default:
		return nil, nil
	}
	if proxy == nil {
		return nil, nil
	}
	host := strings.ToLower(r.URL.Hostname())
	if host == "localhost" || net.ParseIP(host).IsLoopback() {
		return nil, nil
	}
	for _, domain := range s.direct {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return nil, nil
		}
	}
	// Preserve Go's protection against an HTTP_PROXY supplied by a CGI header.
	if s.cgi && r.URL.Scheme == "http" {
		return nil, errors.New("refusing to use HTTP_PROXY in a CGI environment")
	}
	return proxy, nil
}
