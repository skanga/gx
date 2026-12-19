// Package webfetch retrieves public documents requested by the coding agent.
package webfetch

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"

	"gx/internal/model"
)

var errMalformed = errors.New("web_fetch url is malformed")
var errNonPublic = errors.New("web_fetch only fetches known public HTTP(S) URLs")

var errCredentialed = errors.New("web_fetch refuses credential-bearing URLs")
var errUnsupportedScheme = errors.New("web_fetch url must start with http:// or https://")
var errURLTooLong = errors.New(`web_fetch field "url" must be at most 2000 bytes`)

type Target struct {
	url       *url.URL
	submitted string
}

func ParseArguments(raw string) (*Target, error) {
	var fields map[string]json.RawMessage
	if !json.Valid([]byte(raw)) {
		return nil, errors.New("web_fetch arguments must be valid JSON")
	}
	if json.Unmarshal([]byte(raw), &fields) != nil || fields == nil {
		return nil, errors.New("web_fetch arguments must be an object")
	}
	for name := range fields {
		if name != "url" {
			return nil, fmt.Errorf(`web_fetch field "%s" is not allowed`, model.ContextScalar(name))
		}
	}
	value, ok := fields["url"]
	if !ok {
		return nil, errors.New(`web_fetch field "url" is required`)
	}
	var submitted string
	if string(value) == "null" || json.Unmarshal(value, &submitted) != nil {
		return nil, errors.New(`web_fetch field "url" must be a string`)
	}
	u, err := normalize(strings.Trim(submitted, " \r\t\n"))
	if err != nil {
		return nil, err
	}
	return &Target{url: u, submitted: submitted}, nil
}

func normalize(raw string) (*url.URL, error) {
	return normalizeURL(raw, false)
}

// Resolve the original Location bytes before parsing. Go's URL resolver
// cleans absolute paths and accepts schemes that fx rejects on redirects.
func redirectTarget(current *url.URL, location string) (*url.URL, error) {
	if location == "" {
		return nil, errMalformed
	}
	if strings.IndexFunc(location, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return nil, transportCause("ControlByte")
	}
	ref, _, _ := strings.Cut(location, "#")
	base := current.Scheme + "://" + current.Host
	var absolute string
	switch {
	case ref == "":
		absolute = current.String()
	case strings.HasPrefix(ref, "https://"), strings.HasPrefix(ref, "http://"):
		absolute = ref
	case strings.HasPrefix(ref, "//"):
		absolute = current.Scheme + ":" + ref
	case strings.HasPrefix(ref, "/"):
		absolute = base + ref
	default:
		if i := strings.IndexAny(ref, ":/?"); i >= 0 && ref[i] == ':' {
			return nil, errUnsupportedScheme
		}
		// Only relative paths collapse dot segments and repeated slashes.
		// Keep escaped separators and the query outside path normalization.
		rawPath := current.EscapedPath()
		relative, _, _ := strings.Cut(ref, "?")
		joined := rawPath[:strings.LastIndexByte(rawPath, '/')+1] + relative
		clean := path.Clean(joined)
		if clean != "/" && strings.HasSuffix(joined, "/") {
			clean += "/"
		}
		absolute = base + clean + ref[len(relative):]
	}
	next, err := normalizeURL(absolute, true)
	if err != nil {
		return nil, err
	}
	if next.Port() != current.Port() {
		return nil, transportCause("PortChanged")
	}
	if strings.TrimPrefix(next.Hostname(), "www.") != strings.TrimPrefix(current.Hostname(), "www.") {
		return nil, &Redirect{next}
	}
	return next, nil
}

func normalizeURL(raw string, redirect bool) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New(`web_fetch field "url" must not be empty`)
	}
	if len(raw) > 2000 {
		return nil, errURLTooLong
	}
	if strings.IndexFunc(raw, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return nil, errMalformed
	}
	if _, err := url.PathUnescape(raw); err != nil {
		return nil, errMalformed
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || !(strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "http")) {
		return nil, errUnsupportedScheme
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if authority == "" {
		if redirect {
			return nil, errMalformed
		}
		return nil, errors.New("web_fetch url must include a host")
	}
	if strings.Contains(authority, "@") {
		return nil, errCredentialed
	}
	if redirect && strings.HasPrefix(authority, "[") {
		if host, _, ok := strings.Cut(authority, "]"); ok && strings.Contains(host, "%") {
			return nil, transportCause("ScopeIdRejected")
		}
	}
	if strings.Contains(authority, "%") || strings.HasSuffix(authority, ":") {
		return nil, errMalformed
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errMalformed
	}
	if u.Hostname() == "" {
		if redirect {
			return nil, errMalformed
		}
		return nil, errors.New("web_fetch url must include a host")
	}
	if strings.IndexFunc(u.Hostname(), func(r rune) bool { return r > 127 }) >= 0 {
		return nil, errMalformed
	}
	host := strings.ToLower(u.Hostname())
	bracketed := strings.HasPrefix(authority, "[")
	if !bracketed {
		host = strings.TrimSuffix(host, ".")
	}
	ip, err := netip.ParseAddr(host)
	if err == nil {
		if ip.Is6() != bracketed {
			return nil, errMalformed
		}
		if !publicIP(ip) {
			return nil, errNonPublic
		}
	} else {
		if bracketed || strings.Contains(host, ":") || strings.Contains(host, "0x") {
			return nil, errMalformed
		}
		labels := strings.Split(host, ".")
		numeric := 0
		for _, label := range labels {
			if len(label) > 1 && label[0] == '0' {
				return nil, errMalformed
			}
			if strings.Trim(label, "0123456789") != "" {
				break
			}
			if _, err := strconv.ParseUint(label, 10, 8); err != nil {
				return nil, errMalformed
			}
		}
		for _, label := range labels {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return nil, errMalformed
			}
			if strings.Trim(label, "0123456789") == "" {
				numeric++
			}
			for _, r := range label {
				if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
					return nil, errMalformed
				}
			}
		}
		if numeric > 0 && (len(labels) == 4 || len(labels) > 1 && numeric == len(labels)) {
			return nil, errMalformed
		}
		if redirect && len(labels) == 1 {
			return nil, errMalformed
		}
		if len(labels) == 1 || host == "metadata.goog" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".localdomain") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
			return nil, errNonPublic
		}
	}
	port := u.Port()
	if bracketed {
		host = "[" + host + "]"
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return nil, errMalformed
		}
		if n != 443 && !(strings.EqualFold(scheme, "http") && n == 80) {
			host += ":" + strconv.FormatUint(n, 10)
		}
	}
	if path, _, _ := strings.Cut(rest[len(authority):], "#"); strings.Contains(path, " ") {
		if redirect {
			return nil, transportCause("RequestTargetWhitespace")
		}
		return nil, errMalformed
	}
	u.Scheme, u.Host, u.Fragment, u.RawFragment = "https", host, "", ""
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

var excludedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3ff0::/12"),
}

var nat64 = netip.MustParsePrefix("64:ff9b::/96")
var globalIPv6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	if nat64.Contains(ip) {
		b := ip.As16()
		return publicIP(netip.AddrFrom4([4]byte(b[12:])))
	}
	if ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	for _, prefix := range excludedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func (t *Target) Domain() string {
	host := t.url.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "domain:" + host
}
