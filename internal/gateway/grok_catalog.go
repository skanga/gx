package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/model"
)

const grokModelsURL = "https://cli-chat-proxy.grok.com/v1/models"
const grokModalitiesURL = "https://api.x.ai/v1/language-models"

func FetchGrokCatalog(parent context.Context) ([]CatalogEntry, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	path, err := ProfileKeyPath("grok-auth.json")
	if err != nil {
		return nil, err
	}
	session, err := currentGrokSession(ctx, path)
	if ctx.Err() != nil {
		return nil, grokCatalogContextError(ctx)
	}
	if err != nil {
		return nil, CatalogError("AuthenticationRejected")
	}
	return loadGrokCatalog(parent, ctx, session, nil)
}

// FetchHostGrokCatalog leaves authentication to the SDK host.
func FetchHostGrokCatalog(parent context.Context, client *http.Client) ([]CatalogEntry, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	return loadGrokCatalog(parent, ctx, grokSession{}, client)
}

func loadGrokCatalog(parent, ctx context.Context, session grokSession, client *http.Client) ([]CatalogEntry, error) {
	inventory, err := grokCatalogBody(ctx, grokModelsURL, session, client)
	if err != nil {
		return nil, err
	}
	entries, err := parseGrokInventory(inventory)
	if err != nil {
		return nil, err
	}
	metadata, _ := grokCatalogBody(ctx, grokModalitiesURL, session, client)
	if parent.Err() != nil {
		return nil, grokCatalogContextError(parent)
	}
	vision := grokVision(metadata)
	for i := range entries {
		entries[i].Vision = vision[entries[i].ID]
	}
	return entries, nil
}

func grokCatalogContextError(ctx context.Context) CatalogError {
	if ctx.Err() == context.DeadlineExceeded {
		return CatalogError("TransportFailure")
	}
	return CatalogError("Cancelled")
}

func grokCatalogBody(ctx context.Context, endpoint string, session grokSession, client *http.Client) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if client == nil {
		req.Header.Set("Authorization", "Bearer "+session.Token)
	}
	if endpoint == grokModelsURL {
		if client == nil {
			req.Header.Set("x-userid", session.Account)
		}
		req.Header.Set("X-XAI-Token-Auth", "xai-grok-cli")
		req.Header.Set("x-grok-client-version", "1.0.92")
		req.Header.Set("x-grok-client-identifier", "gx")
	}
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, grokCatalogContextError(ctx)
		}
		return nil, CatalogError("TransportFailure")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case 401, 403:
		return nil, CatalogError("AuthenticationRejected")
	case 429:
		return nil, CatalogError("RateLimited")
	default:
		if resp.StatusCode >= 500 && resp.StatusCode < 600 {
			return nil, CatalogError("GatewayUnavailable")
		}
		return nil, CatalogError("Unavailable")
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if ctx.Err() != nil {
		return nil, grokCatalogContextError(ctx)
	}
	if err != nil || len(body) > limit || !utf8.Valid(body) {
		return nil, CatalogError("MalformedResponse")
	}
	return body, nil
}

func grokCatalogArray(body []byte, key string) []any {
	var doc map[string]any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if d.Decode(&doc) != nil || d.Decode(new(any)) != io.EOF {
		return nil
	}
	rows := array(doc[key])
	if len(rows) > 128 {
		return nil
	}
	return rows
}

func grokModelID(id string) bool {
	return len(id) > 0 && len(id) <= 1024 && strings.IndexFunc(id, func(r rune) bool { return r <= 0x20 || r == 0x7f }) < 0
}

func parseGrokInventory(body []byte) ([]CatalogEntry, error) {
	const malformed = CatalogError("MalformedResponse")
	rows := grokCatalogArray(body, "data")
	if rows == nil {
		return nil, malformed
	}
	entries := make([]CatalogEntry, 0, len(rows))
	for _, row := range rows {
		m := object(row)
		backend := text(m["api_backend"])
		if backend == "" {
			return nil, malformed
		}
		if backend != "responses" {
			continue
		}
		e := CatalogEntry{ID: text(m["model"]), ContextWindow: catalogUint32(m["context_window"]), MaxTokens: catalogUint32(m["max_completion_tokens"]), Fast: true, Efforts: []string{}}
		efforts := array(m["reasoning_efforts"])
		supported, ok := m["supports_reasoning_effort"].(bool)
		if !grokModelID(e.ID) || e.ContextWindow == 0 || (m["max_completion_tokens"] != nil && e.MaxTokens == 0) || !ok || efforts == nil || len(efforts) > 16 || supported != (len(efforts) > 0) {
			return nil, malformed
		}
		for _, v := range efforts {
			level, err := model.ParseEffort(text(object(v)["value"]))
			if err != nil || level == "auto" || slices.Contains(e.Efforts, level) {
				return nil, malformed
			}
			e.Efforts = append(e.Efforts, level)
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func grokVision(body []byte) map[string]bool {
	vision := make(map[string]bool)
	for _, row := range grokCatalogArray(body, "models") {
		m := object(row)
		id := text(m["id"])
		inputs, exists := m["input_modalities"]
		modes := array(inputs)
		if !grokModelID(id) || (exists && modes == nil) || len(modes) > 32 {
			return nil
		}
		image := false
		for _, v := range modes {
			mode, ok := v.(string)
			if !ok {
				return nil
			}
			image = image || mode == "image"
		}
		if _, seen := vision[id]; !seen {
			vision[id] = image
		}
	}
	return vision
}

// DiagnosticGrokCatalog never rotates a login during doctor.
func DiagnosticGrokCatalog(ctx context.Context) ([]CatalogEntry, error) {
	access, err := LocalGrokCredential()
	if err != nil || !access.Expires.After(time.Now()) {
		return nil, CatalogError("AuthenticationRejected")
	}
	return loadGrokCatalog(ctx, ctx, grokSession{Token: access.Token, Account: access.Account}, nil)
}
