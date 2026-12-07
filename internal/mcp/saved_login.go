package mcp

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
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

func savedAccess(ctx context.Context, storage, cwd string, s Server) string {
	if s.Transport != "http" || s.Status != "not_started" || (s.Source != "profile" && s.Source != "mod" && s.Source != "project") {
		return ""
	}
	for k := range s.headers {
		if strings.EqualFold(k, "Authorization") {
			return ""
		}
	}
	encoded, found, err := storedCredential(ctx, storage, cwd, s, false)
	if err != nil || !found {
		return ""
	}
	var c struct {
		Access, Method string
		ClientID       *string `json:"client_id"`
		Resource       *string `json:"resource"`
		Expires        *int64  `json:"expires_at_ms"`
		TokenEndpoint  string  `json:"token_endpoint"`
		Revoke         *string `json:"revocation_endpoint"`
	}
	if json.Unmarshal([]byte(encoded), &c) != nil || c.Access == "" || c.Resource == nil || c.ClientID == nil || (c.Expires != nil && *c.Expires <= time.Now().UnixMilli()) {
		return ""
	}
	switch c.Method {
	case "none", "client_secret_basic", "client_secret_post":
	default:
		return ""
	}
	if !oauthEndpointAllowed(c.TokenEndpoint, s.endpoint) || (c.Revoke != nil && !oauthEndpointAllowed(*c.Revoke, s.endpoint)) {
		return ""
	}
	for i := 0; i < len(c.Access); i++ {
		if c.Access[i] < 0x20 || c.Access[i] > 0x7e {
			return ""
		}
	}
	return c.Access
}
