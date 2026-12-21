package gateway

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

func gatewayOrigin(raw string) (string, error) {
	if strings.Trim(raw, " \t\r\n") == "" {
		return defaultOrigin, nil
	}
	invalid := errors.New("it is not a valid URL")
	if strings.IndexFunc(raw, func(r rune) bool { return r <= 32 || r == 127 }) >= 0 || !utf8.ValidString(raw) {
		return "", invalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return "", invalid
	}
	if u.Scheme != "http" {
		return "", errors.New("it is not an http:// address")
	}
	if u.User != nil {
		return "", errors.New("it has a user name or password")
	}
	if u.Host == "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return "", invalid
	}
	if u.Port() == "" {
		return "", errors.New("it has no port")
	}
	if _, _, err := net.SplitHostPort(u.Host); err != nil {
		return "", invalid
	}
	if _, err := strconv.ParseUint(u.Port(), 10, 16); err != nil {
		return "", invalid
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return strings.TrimRight(raw, "/"), nil
	}
	return "", errors.New("its host is not a loopback address")
}

var schemePrefix = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)

// OriginWarning handles malformed URLs too. Passwords can contain separators,
// so hide everything through the last @ before looking for a query or fragment.
func OriginWarning() string {
	raw := os.Getenv("GX_GATEWAY_BASE_URL")
	_, err := gatewayOrigin(raw)
	if err == nil {
		return ""
	}
	if at := strings.LastIndexByte(raw, '@'); at >= 0 {
		raw = schemePrefix.FindString(raw) + "[redacted]@" + raw[at+1:]
	}
	base, _, fragment := strings.Cut(raw, "#")
	shown, _, query := strings.Cut(base, "?")
	if query {
		shown += "?[redacted]"
	}
	if fragment {
		shown += "#[redacted]"
	}
	shown = SafeLine(shown)
	if len(shown) > 200 {
		end := 200
		for !utf8.RuneStart(shown[end]) {
			end--
		}
		shown = shown[:end] + "…"
	}
	return fmt.Sprintf("GX_GATEWAY_BASE_URL=%s is ignored: %s. gx uses the default gateway. Set a loopback HTTP address with a port, such as http://127.0.0.1:8080.", shown, err)
}
