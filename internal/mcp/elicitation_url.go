package mcp

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// BrowserRequest keeps the destination as written. Only the displayed host is decoded.
type BrowserRequest struct {
	URL, Host string
	id        string
}

var validScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)

func browserRequest(raw string) (*BrowserRequest, error) {
	if len(raw) > 64<<10 || strings.IndexFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f }) >= 0 {
		return nil, malformedRound
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || !validScheme.MatchString(scheme) {
		return nil, malformedRound
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if authority == "" || strings.ContainsAny(authority, "@\\") {
		return nil, malformedRound
	}
	var host, writtenHost, suffix string
	if strings.HasPrefix(authority, "[") {
		close := strings.IndexByte(authority, ']')
		if close < 0 {
			return nil, malformedRound
		}
		ip, err := netip.ParseAddr(authority[1:close])
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return nil, malformedRound
		}
		writtenHost = authority[:close+1]
		host = writtenHost
		suffix = authority[close+1:]
	} else {
		writtenHost = authority
		if i := strings.IndexByte(authority, ':'); i >= 0 {
			writtenHost = authority[:i]
			suffix = authority[i:]
		}
		var err error
		host, err = url.PathUnescape(writtenHost)
		if err != nil || host == "" || !utf8.ValidString(host) || strings.ContainsAny(host, `:/?#@[]\%`) || strings.IndexFunc(host, func(r rune) bool { return r <= 0x20 || r == 0x7f }) >= 0 {
			return nil, malformedRound
		}
	}
	if len(host) > 255 {
		return nil, malformedRound
	}
	if suffix != "" {
		if suffix[0] != ':' || len(suffix) == 1 || strings.Trim(suffix[1:], "0123456789") != "" {
			return nil, malformedRound
		}
		if _, err := strconv.ParseUint(suffix[1:], 10, 16); err != nil {
			return nil, malformedRound
		}
	}
	loopback := (len(writtenHost) == len("localhost") && strings.EqualFold(writtenHost, "localhost")) || writtenHost == "127.0.0.1" || writtenHost == "[::1]"
	if !strings.EqualFold(scheme, "https") && !(strings.EqualFold(scheme, "http") && loopback) {
		return nil, unsafeDestination
	}
	return &BrowserRequest{URL: raw, Host: host}, nil
}
