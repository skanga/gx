package provider

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/gateway"
	"gx/internal/googleauth"
)

var geminiLineup = []string{"gemini-4-neon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-3.5-flash-lite"}
var geminiID = regexp.MustCompile("^[a-z0-9._-]+$")
var nonChatModels = strings.Fields("-tts -image nano-banana lyria transcribe embedding -live native-audio computer-use robotics deep-research antigravity genie")

type listedGoogleModel struct {
	Name, DisplayName                 string
	InputTokenLimit, OutputTokenLimit uint64
	SupportedGenerationMethods        []string
}

func googleDisplayName(id, listed string) string {
	switch id {
	case "gemini-4-neon":
		return "Gemini 4 Neon"
	case "gemini-4-carbon":
		return "Gemini 4 Carbon"
	case "gemini-4-hydrogen":
		return "Gemini 4 Hydrogen"
	case "gemini-3.5-flash-lite":
		return "Gemini 3.5 Flash-Lite"
	}
	name := strings.Trim(listed, " ")
	if len(name) > 0 && len(name) <= 128 && strings.IndexFunc(name, func(r rune) bool { return r < ' ' || r > '~' }) < 0 {
		return name
	}
	if id == "gemini-flash-lite-latest" {
		return "Gemini 3.5 Flash-Lite"
	}
	return id
}

func googleCatalogRow(id string, listed listedGoogleModel) CatalogModel {
	known := slices.Contains(geminiLineup, id) || id == "gemini-flash-lite-latest"
	limit := func(value uint64, fallback uint32) uint32 {
		if known || value == 0 {
			return fallback
		}
		return uint32(min(value, math.MaxUint32))
	}
	levels := []string{}
	switch id {
	case "gemini-4-neon", "gemini-4-hydrogen":
		levels = []string{"low", "medium", "high", "xhigh"}
	case "gemini-4-carbon":
		levels = []string{"low", "medium", "high"}
	case "gemini-3.5-flash-lite", "gemini-flash-lite-latest":
		levels = []string{"minimal", "low", "medium", "high"}
	}
	return CatalogModel{ID: id, DisplayName: googleDisplayName(id, listed.DisplayName), Source: "google", Capabilities: &Capabilities{
		ImageInput: &known, Efforts: levels,
		ContextWindow:   limit(listed.InputTokenLimit, 1048576),
		MaxOutputTokens: limit(listed.OutputTokenLimit, 65536),
	}}
}

// ListGoogleModels also reports whether the request used the public catalog.
func (c *Client) ListGoogleModels(ctx context.Context) ([]CatalogModel, bool, error) {
	if c.HostCredentials {
		return builtinGoogleModels(), false, nil
	}
	plan, err := googleauth.UsePlan(c.GoogleCredentialSource)
	if err != nil {
		return nil, false, err
	}
	var key string
	if !plan {
		key, _, err = gateway.GeminiCredential(ctx, c.APIKey)
	}
	if err != nil {
		return nil, false, err
	}
	if key != "" {
		timed, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if rows := c.googleLiveModels(timed, key); len(rows) > 0 {
			return rows, false, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return builtinGoogleModels(), !plan && key == "", nil
}

func builtinGoogleModels() []CatalogModel {
	var rows []CatalogModel
	for _, id := range geminiLineup {
		rows = append(rows, googleCatalogRow(id, listedGoogleModel{}))
	}
	return rows
}

func (c *Client) googleLiveModels(ctx context.Context, key string) []CatalogModel {
	query := url.Values{"pageSize": {"1000"}}
	seen := map[string]bool{}
	var rows []CatalogModel
	count := 0
	for range 4 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL()+"/models?"+query.Encode(), nil)
		if err != nil {
			return nil
		}
		req.Header.Set("x-goog-api-key", key)
		resp, err := c.httpClient().Do(req)
		if err != nil {
			return nil
		}
		const bound = 1 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, bound+1))
		resp.Body.Close()
		var page struct {
			Models        []listedGoogleModel
			NextPageToken string
		}
		if resp.StatusCode != 200 || err != nil || len(data) > bound || !utf8.Valid(data) || json.Unmarshal(data, &page) != nil {
			return nil
		}
		count += len(page.Models)
		if count > 512 {
			return nil
		}
		for _, m := range page.Models {
			id, ok := strings.CutPrefix(m.Name, "models/")
			if !ok || seen[id] || len(id) > 1024 || !geminiID.MatchString(id) {
				continue
			}
			if strings.HasPrefix(id, "gemini-2.5-") || !slices.Contains(m.SupportedGenerationMethods, "generateContent") {
				continue
			}
			if slices.ContainsFunc(nonChatModels, func(marker string) bool { return strings.Contains(id, marker) }) {
				continue
			}
			seen[id] = true
			rows = append(rows, googleCatalogRow(id, m))
		}
		if page.NextPageToken == "" {
			rank := func(id string) int {
				i := slices.Index(geminiLineup[:3], id)
				if i < 0 {
					return 3
				}
				return i
			}
			slices.SortStableFunc(rows, func(a, b CatalogModel) int { return rank(a.ID) - rank(b.ID) })
			return rows
		}
		query.Set("pageToken", page.NextPageToken)
	}
	return nil
}
