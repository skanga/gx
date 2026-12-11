package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// A public MCP server may use a separate authorization server. Only local
// MCP servers may use loopback authorization endpoints.
func oauthEndpointAllowed(raw, server string) bool {
	if validateEndpoint(raw) != nil {
		return false
	}
	u, _ := url.Parse(raw)
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	local := func(h string) bool {
		ip, _ := netip.ParseAddr(h)
		return h == "localhost" || strings.HasSuffix(h, ".localhost") || ip.Unmap().IsLoopback()
	}
	if local(host) {
		s, err := url.Parse(server)
		return err == nil && local(strings.ToLower(strings.TrimSuffix(s.Hostname(), ".")))
	}
	switch host {
	case "metadata", "metadata.google.internal", "metadata.azure.internal":
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return true
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	if ip.Is4() {
		v := ip.As4()
		return v[0] != 0 && v[0] < 224 && !(v[0] == 100 && v[1] >= 64 && v[1] <= 127) && !(v[0] == 198 && (v[1] == 18 || v[1] == 19))
	}
	return true
}

type savedGrant struct {
	Access, Method, Refresh string
	Secret                  string  `json:"client_secret"`
	Skew                    *int64  `json:"skew_ms"`
	ClientID                *string `json:"client_id"`
	Resource                *string `json:"resource"`
	Expires                 *int64  `json:"expires_at_ms"`
	TokenEndpoint           string  `json:"token_endpoint"`
	Revoke                  *string `json:"revocation_endpoint"`
}

type unreadableStore struct {
	storage string
	cause   error
}

func (e unreadableStore) Error() string {
	location := safeText(filepath.Join(e.storage, "mcp-credentials", "credentials-v3.json"))
	if errors.Is(e.cause, badStore) {
		return location + " couldn't be read: a newer gx saved it, or it's damaged"
	}
	return fmt.Sprintf("%s couldn't be read: %v", location, safeText(e.cause.Error()))
}

func (e unreadableStore) Unwrap() error { return e.cause }

func storeUnreadable(err error) bool {
	var unread unreadableStore
	return errors.As(err, &unread)
}

func signInStoreError(action, name, storage string, err error) error {
	return fmt.Errorf("Can't %s %s: %w. Repair or restore the file, then try again.", action, safeText(name), unreadableStore{storage, err})
}

func readGrant(ctx context.Context, storage, cwd string, s Server) (c savedGrant, encoded string, err error) {
	if s.Transport != "http" || s.Status != "not_started" || (s.Source != "profile" && s.Source != "mod" && s.Source != "project") {
		return savedGrant{}, "", nil
	}
	for k := range s.headers {
		if strings.EqualFold(k, "Authorization") {
			return savedGrant{}, "", nil
		}
	}
	encoded, found, err := storedCredential(ctx, storage, cwd, s, nil)
	if err != nil {
		return savedGrant{}, "", unreadableStore{storage, err}
	}
	if !found {
		return savedGrant{}, "", nil
	}
	if json.Unmarshal([]byte(encoded), &c) != nil || !validAccessToken(c.Access) || c.Resource == nil || c.ClientID == nil {
		return savedGrant{}, "", nil
	}
	switch c.Method {
	case "none", "client_secret_basic", "client_secret_post":
	default:
		return savedGrant{}, "", nil
	}
	if !oauthEndpointAllowed(c.TokenEndpoint, s.endpoint) || (c.Revoke != nil && !oauthEndpointAllowed(*c.Revoke, s.endpoint)) {
		return savedGrant{}, "", nil
	}
	return c, encoded, nil
}

func (c savedGrant) expired() bool { return c.Expires != nil && *c.Expires <= time.Now().UnixMilli() }
func (c savedGrant) refreshDue() bool {
	if c.Expires == nil || c.Refresh == "" {
		return false
	}
	skew := int64(30000)
	if c.Skew != nil {
		skew = *c.Skew
	}
	now := time.Now().UnixMilli()
	return skew > math.MaxInt64-now || now+skew >= *c.Expires
}
