package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type issuerMetadata struct {
	Issuer         string   `json:"issuer"`
	Authorize      string   `json:"authorization_endpoint"`
	Token          string   `json:"token_endpoint"`
	Register       string   `json:"registration_endpoint"`
	Revoke         *string  `json:"revocation_endpoint"`
	PKCE           []string `json:"code_challenge_methods_supported"`
	AuthMethods    []string `json:"token_endpoint_auth_methods_supported"`
	Scopes         []string `json:"scopes_supported"`
	CheckIssuer    bool     `json:"authorization_response_iss_parameter_supported"`
	ClientMetadata bool     `json:"client_id_metadata_document_supported"`
}

func loginHTTPClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func loginJSON(ctx context.Context, method, address string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return errors.New("invalid OAuth endpoint")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := loginHTTPClient().Do(req)
	if err != nil {
		return errors.New("OAuth endpoint did not respond")
	}
	defer resp.Body.Close()
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode/100 != 2 || media != "application/json" && !strings.HasSuffix(media, "+json") {
		return errors.New("OAuth endpoint did not return JSON")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, out) != nil {
		return errors.New("invalid OAuth JSON response")
	}
	return nil
}

func endpointOrigin(u *url.URL) string { return u.Scheme + "://" + u.Host }

// OAuth metadata may spell out a default port even when the configured
// server omits it. Keep URLs intact for requests and issuer comparisons.
func sameLoginOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) int {
		if u.Port() != "" {
			n, err := strconv.ParseUint(u.Port(), 10, 16)
			if err != nil {
				return -1
			}
			return int(n)
		}
		if u.Scheme == "https" {
			return 443
		}
		return 80
	}
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func resourceMatches(endpoint *url.URL, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || validateEndpoint(raw) != nil || !sameLoginOrigin(endpoint, u) {
		return false
	}
	path := strings.TrimRight(endpoint.EscapedPath(), "/")
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func probeLogin(ctx context.Context, s Server, access string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":0,"method":"server/discover","params":{}}`))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range s.headers {
		if !strings.EqualFold(k, "Authorization") {
			req.Header.Set(k, v)
		}
	}
	if access != "" {
		req.Header.Set("Authorization", "Bearer "+access)
	}
	return loginHTTPClient().Do(req)
}

func discoverLogin(ctx context.Context, s Server, probe *http.Response) (issuerMetadata, string, []string, error) {
	var meta issuerMetadata
	endpoint, err := url.Parse(s.endpoint)
	if err != nil {
		return meta, "", nil, err
	}
	var candidates, scopes []string
	if probe != nil {
		if probe.StatusCode == 401 || probe.StatusCode == 403 {
			params := bearerParameters(probe.Header)
			scopes = strings.Fields(params["scope"])
			if v := params["resource_metadata"]; v != "" {
				u, err := endpoint.Parse(v)
				if err == nil && sameLoginOrigin(endpoint, u) && validateEndpoint(u.String()) == nil {
					candidates = append(candidates, u.String())
				}
			}
		}
	}
	root := endpointOrigin(endpoint) + "/.well-known/oauth-protected-resource"
	candidates = append(candidates, root+strings.TrimRight(endpoint.EscapedPath(), "/"), root)
	var resource, issuer string
	var resourceScopes []string
	for _, candidate := range slices.Compact(candidates) {
		var doc struct {
			Resource string
			Servers  []string `json:"authorization_servers"`
			Scopes   []string `json:"scopes_supported"`
		}
		if loginJSON(ctx, "GET", candidate, nil, &doc) != nil || !resourceMatches(endpoint, doc.Resource) || len(doc.Servers) == 0 {
			continue
		}
		issuer, resource, resourceScopes = doc.Servers[0], doc.Resource, doc.Scopes
		break
	}
	if issuer == "" || !oauthEndpointAllowed(issuer, s.endpoint) {
		return meta, "", nil, errors.New("no usable authorization server in resource metadata")
	}
	if s.oauth.Issuer != "" && issuer != s.oauth.Issuer {
		return meta, "", nil, errors.New("authorization server differs from configured issuer")
	}
	if s.oauth.Resource != "" && resourceMatches(endpoint, s.oauth.Resource) {
		resource = s.oauth.Resource
	}
	u, _ := url.Parse(issuer)
	path := strings.TrimRight(u.EscapedPath(), "/")
	base := endpointOrigin(u)
	candidates = []string{base + "/.well-known/oauth-authorization-server" + path, base + "/.well-known/openid-configuration" + path}
	if path != "" {
		candidates = append(candidates, base+path+"/.well-known/openid-configuration")
	}
	for _, candidate := range candidates {
		meta = issuerMetadata{}
		if loginJSON(ctx, "GET", candidate, nil, &meta) != nil {
			continue
		}
		if meta.Issuer != issuer || !slices.Contains(meta.PKCE, "S256") || validateEndpoint(meta.Authorize) != nil || !oauthEndpointAllowed(meta.Token, s.endpoint) || meta.Register != "" && !oauthEndpointAllowed(meta.Register, s.endpoint) || meta.Revoke != nil && !oauthEndpointAllowed(*meta.Revoke, s.endpoint) {
			continue
		}
		if len(scopes) == 0 {
			scopes = s.oauth.Scopes
		}
		if len(scopes) == 0 {
			scopes = resourceScopes
		}
		if len(scopes) == 0 {
			scopes = meta.Scopes
		}
		return meta, resource, scopes, nil
	}
	return meta, "", nil, errors.New("no usable authorization server metadata with S256 support")
}
