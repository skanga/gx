package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/profile"
)

const PublicCatalogNotice = "Using the public model catalog; sign in with Vercel or use an AI Gateway API key for team-private models."

type CatalogEntry struct {
	FastVariantOf string `json:"-"`
	ContextWindow uint32 `json:"-"`
	MaxTokens     uint32 `json:"-"`
	TokenPass     bool   `json:"-"`
	Vision        bool   `json:"-"`

	ID                     string   `json:"id"`
	Name                   string   `json:"name,omitempty"`
	Efforts                []string `json:"efforts"`
	Fast                   bool     `json:"fast"`
	Ultrafast              bool     `json:"ultrafast"`
	toolUse                bool
	tier, provider, lineup int
	released               int64
}
type Catalog struct {
	Entries      []CatalogEntry
	PublicNotice string
	source       string
}

func (c Catalog) PickerNotice() string {
	if c.PublicNotice != "" {
		return c.PublicNotice
	}
	switch c.source {
	case "Vercel login":
		return "Gateway catalog: authenticated with gx login."
	case "API key":
		return "Note: Gateway catalog is authenticated with an API key"
	case "Vercel OIDC":
		return "Gateway catalog: authenticated with the Vercel session."
	case "stored API key":
		return "Gateway catalog: authenticated with the stored API key."
	}
	return "Using an authenticated AI Gateway catalog."
}

type CatalogError string

func (e CatalogError) Error() string {
	return e.Message("AI Gateway")
}

func (e CatalogError) Message(service string) string {
	detail := "Unavailable"
	switch e {
	case "MalformedResponse", "AuthenticationRejected":
		detail = string(e)
	case "TransportFailure":
		detail = "couldn't connect to " + service + "; check your network connection or firewall"
	case "Cancelled":
		detail = "the request was cancelled"
	}
	return "could not list models: " + detail
}

type catalogHTTPError struct {
	CatalogError
	status int
}

func (e catalogHTTPError) Unwrap() error { return e.CatalogError }

func CatalogRetryNotice(err error) string {
	var failure catalogHTTPError
	if errors.As(err, &failure) && (failure.status == 501 || failure.status == 505) {
		return ""
	}
	switch {
	case errors.Is(err, CatalogError("RateLimited")):
		return "AI Gateway rate limited model discovery; gx retries automatically."
	case errors.Is(err, CatalogError("TransportFailure")), errors.Is(err, CatalogError("GatewayUnavailable")):
		return "Could not reach AI Gateway; gx retries automatically."
	}
	return ""
}

func FetchCatalog(ctx context.Context) (Catalog, error) { return fetchCatalog(ctx, true) }

// FetchPrivateCatalog verifies that the selected credential can access the gateway.
func FetchPrivateCatalog(ctx context.Context) (Catalog, error) { return fetchCatalog(ctx, false) }

// ModelForSource verifies a credential choice against its own private catalog
// before that choice becomes the profile default.
func ModelForSource(ctx context.Context, source, preferredModel string) (string, error) {
	auth, err := catalogCredentialForSource(ctx, source)
	if err != nil {
		return "", err
	}
	catalog, err := catalogFor(ctx, auth, false)
	if err != nil {
		return "", err
	}
	return catalog.selectModel(preferredModel)
}

func catalogCredentialForSource(ctx context.Context, source string) (RequestAuth, error) {
	if !profile.IsGatewayCredentialSource(source) {
		return RequestAuth{}, errors.New("unrecognized Gateway credential source")
	}
	auth, err := resolveSource(ctx, true, source)
	if err == nil && (auth.Key == "" || source == "fx_login" && auth.Team == "") {
		err = CatalogError("AuthenticationRejected")
	}
	return auth, err
}

func (catalog Catalog) selectModel(preferredModel string) (string, error) {
	for _, entry := range catalog.Entries {
		if entry.ID == preferredModel {
			return preferredModel, nil
		}
	}
	if len(catalog.Entries) == 0 {
		return "", errors.New("target model catalog is empty")
	}
	return catalog.PickerEntries()[0].ID, nil
}

func fetchCatalog(ctx context.Context, publicFallback bool) (Catalog, error) {
	auth, err := RequestCredential(ctx)
	if err != nil && (!publicFallback || ctx.Err() != nil) {
		return Catalog{}, err
	}
	var refresh loginRefreshError
	var notice string
	switch {
	case err == nil && auth.Source == "Vercel login" && auth.Team == "":
		if !publicFallback {
			return Catalog{}, CatalogError("AuthenticationRejected")
		}
		notice = "Choose a Vercel team to load its private models."
	case err == nil:
		return catalogFor(ctx, auth, publicFallback)
	case errors.Is(err, errLoginExpired):
		notice = "Vercel sign-in must refresh before team-private models can load."
	case errors.As(err, &refresh):
		notice = "Vercel sign-in refresh failed; using the public model catalog."
	default:
		return Catalog{}, err
	}
	catalog, err := catalogFor(ctx, RequestAuth{}, true)
	catalog.PublicNotice = notice
	return catalog, err
}
func catalogResponse(ctx context.Context, origin, key, team string) (*http.Response, error) {
	return requestCatalog(ctx, gatewayHTTPClient(), origin, key, team)
}

func requestCatalog(ctx context.Context, client *http.Client, origin, key, team string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/coding-agent/v1/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
		if team != "" {
			req.URL.RawQuery = "teamId=" + team
		}
	}
	resp, err := client.Do(req)
	if ctx.Err() != nil {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, CatalogError("Cancelled")
	}
	if err != nil {
		return nil, CatalogError("TransportFailure")
	}
	return resp, nil
}

func catalogFor(ctx context.Context, auth RequestAuth, publicFallback bool) (Catalog, error) {
	origin, err := Origin()
	if err != nil {
		return Catalog{}, err
	}
	return loadCatalog(ctx, gatewayHTTPClient(), origin, auth, publicFallback)
}

// SDKOrigin is independent of the CLI's local test endpoint and login.
const SDKOrigin = defaultOrigin

func FetchSDKCatalog(ctx context.Context, client *http.Client, key string) (Catalog, error) {
	return loadCatalog(ctx, client, SDKOrigin, RequestAuth{Key: key, Source: "API key"}, false)
}

func loadCatalog(ctx context.Context, client *http.Client, origin string, auth RequestAuth, publicFallback bool) (Catalog, error) {
	key := auth.Key
	catalog := Catalog{source: auth.Source}
	if key == "" {
		if !publicFallback {
			return catalog, CatalogError("AuthenticationRejected")
		}
		catalog.PublicNotice = PublicCatalogNotice
	}
	for {
		resp, err := requestCatalog(ctx, client, origin, key, auth.Team)
		if err != nil {
			return catalog, err
		}

		if resp.StatusCode != http.StatusOK {
			// Reuse the connection across team probes with small error responses.
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 32<<10))
			resp.Body.Close()
			switch {
			case resp.StatusCode == 401 || resp.StatusCode == 403:
				if key == "" || !publicFallback {
					return catalog, catalogHTTPError{CatalogError("AuthenticationRejected"), resp.StatusCode}
				}
				key = ""
				catalog.PublicNotice = "Your Gateway credential was rejected; using the public model catalog."
				continue
			case resp.StatusCode == 429:
				return catalog, catalogHTTPError{CatalogError("RateLimited"), resp.StatusCode}
			case resp.StatusCode >= 500 && resp.StatusCode < 600:
				return catalog, catalogHTTPError{CatalogError("GatewayUnavailable"), resp.StatusCode}
			default:
				return catalog, catalogHTTPError{CatalogError("Unavailable"), resp.StatusCode}
			}
		}
		const limit = 16 << 20
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if ctx.Err() != nil {
			return catalog, CatalogError("Cancelled")
		}
		if err != nil || len(body) > limit || !utf8.Valid(body) {
			return catalog, CatalogError("MalformedResponse")
		}
		entries, err := parseCatalog(body)
		catalog.Entries = entries
		return catalog, err
	}
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func array(v any) []any           { a, _ := v.([]any); return a }
func text(v any) string           { s, _ := v.(string); return s }
func catalogUint32(v any) uint32 {
	n, ok := v.(json.Number)
	if !ok {
		return 0
	}
	limit, err := strconv.ParseUint(n.String(), 10, 32)
	if err != nil {
		return 0
	}
	return uint32(limit)
}
func positive(v any) bool {
	s := text(v)
	if n, ok := v.(json.Number); ok {
		s = n.String()
	}
	n, err := strconv.ParseFloat(s, 64)
	return err == nil && n > 0 && !math.IsInf(n, 0)
}
func parseCatalog(body []byte) ([]CatalogEntry, error) {
	var doc map[string]any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&doc); err != nil || array(doc["data"]) == nil || d.Decode(new(any)) != io.EOF {
		return nil, CatalogError("MalformedResponse")
	}
	data := array(doc["data"])
	entries := make([]CatalogEntry, 0, len(data))
	for _, item := range data {
		m := object(item)
		id, ok := m["id"].(string)
		kind, typed := m["type"].(string)
		if !ok || typed && !strings.EqualFold(kind, "language") {
			continue
		}
		e := CatalogEntry{ID: id, Name: strings.TrimSpace(text(m["name"])), Efforts: []string{}}
		if base := text(m["fast_variant_of"]); base != id {
			e.FastVariantOf = base
		}
		e.TokenPass, _ = m["token_pass"].(bool)
		e.ContextWindow = catalogUint32(m["context_window"])
		e.MaxTokens = catalogUint32(m["max_tokens"])
		e.tier, e.provider, e.lineup = modelRank(id)
		if n, ok := m["released"].(json.Number); ok {
			e.released, _ = n.Int64()
		}
		for _, tag := range array(m["tags"]) {
			// A Gateway file-input tag describes documents, not image support.
			if strings.EqualFold(text(tag), "vision") {
				e.Vision = true
			}
			if strings.EqualFold(text(tag), "tool-use") {
				e.toolUse = true
			}
		}
		for _, opt := range array(m["reasoning_options"]) {
			o := object(opt)
			if o["type"] != "effort" || array(o["values"]) == nil {
				continue
			}
			for _, v := range array(o["values"]) {
				if level, err := model.ParseEffort(text(v)); err == nil && level != "auto" {
					e.Efforts = append(e.Efforts, level)
					if len(e.Efforts) == 16 {
						break
					}
				}
			}
			break
		}
		pricing := object(m["pricing"])
		tiers := object(pricing["service_tiers"])
		openai := strings.EqualFold(text(m["owned_by"]), "openai")
		e.Fast = object(pricing["fast"]) != nil || openai && object(tiers["priority"]) != nil
		for _, opt := range array(m["fast_options"]) {
			if object(opt)["type"] == "toggle" {
				e.Fast = true
			}
		}
		ultra := object(tiers["ultrafast"])
		_, cache := pricing["input_cache_read"]
		e.Ultrafast = strings.HasPrefix(id, "openai/") && openai && positive(ultra["input"]) && positive(ultra["output"]) && (!cache || positive(ultra["input_cache_read"]))
		entries = append(entries, e)
	}
	slices.SortStableFunc(entries, func(a, b CatalogEntry) int {
		if a.toolUse != b.toolUse {
			if a.toolUse {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.tier, b.tier), cmp.Compare(a.provider, b.provider), cmp.Compare(a.lineup, b.lineup), cmp.Compare(b.released, a.released), strings.Compare(a.ID, b.ID))
	})
	return entries, nil
}

var providers = []string{"anthropic", "openai", "google", "xai", "deepseek", "meta", "mistral", "alibaba"}
var geminiLineup = []string{"gemini-4-neon", "gemini-4-carbon", "gemini-4-hydrogen"}
var majorVersion = regexp.MustCompile(`(gpt|grok)-([0-9]+)`)

func catalogWords(lower string) []string {
	return strings.FieldsFunc(lower, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
}

func modelRank(id string) (tier, provider, lineup int) {
	prefix, _, hasPrefix := strings.Cut(id, "/")
	provider = slices.Index(providers, prefix)
	if provider < 0 || !hasPrefix {
		provider = len(providers)
	}
	lineup = slices.Index(geminiLineup, strings.TrimPrefix(id, "google/"))
	if lineup >= 0 {
		return 0, provider, lineup
	}
	lineup = len(geminiLineup)
	lower := strings.ToLower(id)
	words := catalogWords(lower)
	switch {
	case strings.Contains(lower, "preview") || slices.Contains(words, "beta"):
		tier = 4
	case strings.Contains(lower, "haiku") || slices.Contains(words, "mini") || slices.Contains(words, "lite"):
		tier = 3
	case strings.Contains(lower, "flash"):
		tier = 2
	case strings.Contains(lower, "opus") || strings.Contains(lower, "sonnet") || slices.Contains(words, "pro") || slices.Contains(words, "o1") || slices.Contains(words, "o3") || slices.Contains(words, "o4"):
		tier = 0
	default:
		tier = 1
		for _, m := range majorVersion.FindAllStringSubmatch(lower, -1) {
			n, err := strconv.ParseUint(m[2], 10, 32)
			if err == nil && (m[1] == "gpt" && n >= 5 || m[1] == "grok" && n >= 4) {
				tier = 0
				break
			}
		}
	}
	return
}

// DiagnosticCatalog checks the stored credential without refreshing a login.
// A public fallback can establish model availability, never authentication.
func DiagnosticCatalog(ctx context.Context) (catalog Catalog, refused bool, err error) {
	auth, err := resolveCredential(ctx, false)
	if err != nil || auth.Key == "" || auth.expires > 0 && auth.expires <= time.Now().Unix() {
		return Catalog{}, false, CatalogError("AuthenticationRejected")
	}
	if auth.Source == "Vercel login" && auth.Team == "" {
		catalog, err = catalogFor(ctx, RequestAuth{}, true)
		return catalog, false, err
	}
	catalog, err = catalogFor(ctx, auth, true)
	return catalog, catalog.PublicNotice != "", err
}
