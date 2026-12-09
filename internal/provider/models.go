package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gx/internal/gateway"
	"gx/internal/model"
)

type CatalogModel struct {
	FastVariantOf string `json:"-"`
	DisplayName   string `json:"-"`
	ID            string `json:"id"`
	Source        string `json:"source"`
	*Capabilities
}
type Capabilities struct {
	TokenPass       bool     `json:"-"`
	ImageInput      *bool    `json:"image_input,omitempty"`
	ContextWindow   uint32   `json:"context_window,omitempty"`
	MaxOutputTokens uint32   `json:"max_output_tokens,omitempty"`
	Efforts         []string `json:"efforts"`
	Fast            bool     `json:"fast"`
	Ultrafast       bool     `json:"ultrafast"`
}

type capabilityCatalog struct {
	notice     string
	connection string
	credential [sha256.Size]byte
	ids        []string
	models     map[string]Capabilities
}

func (c *Client) catalogCredential() [sha256.Size]byte {
	if c.Protocol == "gateway" {
		return gateway.LocalRequestAuth().Fingerprint()
	}
	if c.grok() {
		return c.UsageIdentity()
	}
	return [sha256.Size]byte{}
}

func (c *Client) currentCatalog() *capabilityCatalog {
	cached := c.capabilityCatalog.Load()
	if cached == nil || cached.connection != c.ConnectionID() || cached.credential != c.catalogCredential() {
		return nil
	}
	return cached
}

// DisplayEffort uses capabilities already available to the terminal. Opening
// the agent list must not fetch a catalog or interrupt an active model request.
func (c *Client) DisplayEffort(id, selected string) string {
	if selected == "" || selected == "auto" {
		return ""
	}
	if c.Connection != nil {
		selected = model.EffectiveEffort(c.Connection.ModelMetadata(id).EffortNames(), selected)
	} else if c.Protocol == "codex" || c.Protocol == "gateway" || c.grok() {
		if catalog := c.currentCatalog(); catalog != nil {
			selected = model.EffectiveEffort(catalog.models[id].Efforts, selected)
		}
		if c.Protocol == "codex" && selected == "minimal" {
			selected = "low"
		}
	}
	if selected == "auto" {
		return ""
	}
	return selected
}

// GatewayTurnEffort is empty on routes without in-conversation effort updates.
func (c *Client) GatewayTurnEffort() string {
	if c.Protocol != "gateway" || model.GatewayCompactionVendor(c.Model) != "openai" {
		return ""
	}
	if c.ReasoningEffort != nil {
		if wish := c.ReasoningEffort(); wish != "" {
			return wish
		}
	}
	return "auto"
}

func (c *Client) GatewayEffortLevels(ctx context.Context) ([]string, error) {
	caps, err := c.modelCapabilities(ctx, c.Model)
	return caps.Efforts, err
}

func (c *Client) modelCapabilities(ctx context.Context, id string) (Capabilities, error) {
	if c.Connection != nil {
		caps := connectionCapabilities(c.Connection.ModelMetadata(id))
		if caps.ImageInput == nil && c.textOnlyModel(id) {
			native := false
			caps.ImageInput = &native
		}
		return caps, nil
	}
	cached := c.currentCatalog()
	if cached == nil {
		if _, err := c.Models(ctx); err != nil {
			// Without advertised levels the provider chooses its default.
			// A later turn can retry the catalog independently.
			return Capabilities{}, ctx.Err()
		}
		cached = c.currentCatalog()
		if cached == nil {
			return Capabilities{}, ctx.Err()
		}
	}
	return cached.models[id], nil
}

func (c *Client) Models(ctx context.Context) ([]CatalogModel, error) {
	return c.loadModels(ctx, false)
}

// PickerModels allows browsing a public Gateway catalog when private models are unavailable.
func (c *Client) PickerModels(ctx context.Context) ([]CatalogModel, error) {
	return c.loadModels(ctx, true)
}

func (c *Client) CatalogNotice() string {
	if cached := c.currentCatalog(); cached != nil {
		return cached.notice
	}
	return ""
}

func (c *Client) loadModels(ctx context.Context, browse bool) ([]CatalogModel, error) {
	bound := 30 * time.Second
	if c.Connection != nil {
		bound = timeoutDuration(c.Connection.Timeouts.FirstResponseMS, bound)
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	credential := c.catalogCredential()
	var rows []CatalogModel
	var notice string
	var err error
	if c.Connection != nil {
		notice = "Models from settings and, with fetch_models, the server; explicit model IDs need no catalog."
		rows, err = c.connectionModels(ctx)
	} else if c.Protocol == "gateway" {
		fetch := gateway.FetchPrivateCatalog
		if browse {
			fetch = gateway.FetchCatalog
		}
		rows, notice, err = c.gatewayModels(ctx, fetch)
	} else {
		rows, err = c.fetchModels(ctx)
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cached := &capabilityCatalog{notice: notice, connection: c.ConnectionID(), credential: credential, models: make(map[string]Capabilities, len(rows))}
	for _, row := range rows {
		cached.ids = append(cached.ids, row.ID)
		if row.Capabilities != nil {
			caps := *row.Capabilities
			caps.Efforts = slices.Clone(caps.Efforts)
			cached.models[row.ID] = caps
		}
	}
	c.capabilityCatalog.Store(cached)
	return rows, nil
}

func (c *Client) fetchModels(ctx context.Context) ([]CatalogModel, error) {
	if c.Protocol == "grok" {
		entries, err := gateway.FetchGrokCatalog(ctx)
		if err != nil {
			return nil, err
		}
		rows := make([]CatalogModel, 0, len(entries))
		for _, m := range entries {
			rows = append(rows, CatalogModel{ID: m.ID, Source: "grok", Capabilities: &Capabilities{ImageInput: &m.Vision, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxTokens, Efforts: m.Efforts, Fast: m.Fast}})
		}
		return rows, nil
	}

	if c.Protocol == "google" {
		return c.googleModels(ctx)
	}
	path := "/models"
	if c.Protocol == "codex" {
		path += "?client_version=0.172.0"
	}
	resp, err := c.request(ctx, http.MethodGet, path, "application/json", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	const limit = 4 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit || !utf8.Valid(b) {
		return nil, errors.New("invalid provider model catalog")
	}
	var rows []CatalogModel
	if c.Protocol == "codex" {
		rows, err = codexModels(b)
	} else {
		rows, err = chatModels(b)
	}
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *Client) gatewayModels(ctx context.Context, fetch func(context.Context) (gateway.Catalog, error)) ([]CatalogModel, string, error) {
	cat, err := fetch(ctx)
	if err != nil {
		return nil, "", err
	}
	rows := make([]CatalogModel, 0, len(cat.Entries))
	denied := cat.PublicNotice != "" || c.teamHasNoPass()
	for _, m := range cat.Entries {
		rows = append(rows, CatalogModel{ID: m.ID, Source: "gateway", FastVariantOf: m.FastVariantOf, Capabilities: &Capabilities{TokenPass: m.TokenPass && !denied, ImageInput: &m.Vision, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxTokens, Efforts: m.Efforts, Fast: m.Fast, Ultrafast: m.Ultrafast}})
	}
	return rows, cat.PickerNotice(), nil
}

func chatModels(b []byte) ([]CatalogModel, error) {
	var catalog struct {
		Data []struct {
			ID            string
			ContextWindow uint32 `json:"context_window"`
			ContextLength uint32 `json:"context_length"`
			Architecture  struct {
				Inputs []string `json:"input_modalities"`
			} `json:"architecture"`
			MaxOutput  uint32   `json:"max_output_tokens"`
			Modalities []string `json:"input_modalities"`
		}
	}
	if err := json.Unmarshal(b, &catalog); err != nil || catalog.Data == nil {
		return nil, errors.New("expected a model catalog with a data array")
	}
	rows := make([]CatalogModel, 0, len(catalog.Data))
	for _, m := range catalog.Data {
		if !validModelID(m.ID) {
			return nil, errors.New("invalid model ID in provider catalog")
		}
		row := CatalogModel{ID: m.ID, Source: "chat"}
		window := m.ContextWindow
		if window == 0 {
			window = m.ContextLength
		}
		if m.Modalities == nil {
			m.Modalities = m.Architecture.Inputs
		}
		if window > 0 || m.Modalities != nil {
			row.Capabilities = &Capabilities{ContextWindow: window, MaxOutputTokens: m.MaxOutput, ImageInput: imageCapability(m.Modalities)}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func imageCapability(modalities []string) *bool {
	if modalities == nil {
		return nil
	}
	supported := slices.Contains(modalities, "image")
	return &supported
}

func validModelID(id string) bool {
	return id != "" && len(id) <= 1024 && strings.TrimSpace(id) == id && strings.IndexFunc(id, unicode.IsControl) < 0
}

func codexModels(b []byte) ([]CatalogModel, error) {
	var catalog struct {
		Models []struct {
			ContextWindow uint32   `json:"context_window"`
			MaxOutput     uint32   `json:"max_output_tokens"`
			Modalities    []string `json:"input_modalities"`
			Slug          string
			Visibility    string
			Supported     *bool                     `json:"supported_in_api"`
			Levels        []struct{ Effort string } `json:"supported_reasoning_levels"`
			Tiers         []string                  `json:"additional_speed_tiers"`
		}
	}
	if err := json.Unmarshal(b, &catalog); err != nil || catalog.Models == nil || len(catalog.Models) > 128 {
		return nil, errors.New("invalid Codex model catalog")
	}
	var rows []CatalogModel
	hasReviewer := false
	for _, m := range catalog.Models {
		if m.Supported == nil || m.Visibility == "" {
			return nil, errors.New("missing Codex model visibility or API support")
		}
		if !*m.Supported || m.Visibility != "list" {
			continue
		}
		if !validModelID(m.Slug) || strings.Contains(m.Slug, " ") || len(m.Levels) > 16 || len(m.Tiers) > 32 {
			return nil, errors.New("invalid Codex model entry")
		}
		caps := &Capabilities{ImageInput: imageCapability(m.Modalities), ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutput, Efforts: []string{}, Fast: slices.Contains(m.Tiers, "fast")}
		for _, level := range m.Levels {
			effort, err := model.ParseEffort(level.Effort)
			if err != nil {
				return nil, errors.New("invalid Codex model effort")
			}
			caps.Efforts = append(caps.Efforts, effort)
		}
		rows = append(rows, CatalogModel{ID: m.Slug, Source: "Codex", Capabilities: caps})
		if m.Slug == codexReviewer {
			hasReviewer = true
		}
	}
	if !hasReviewer {
		return nil, fmt.Errorf("Codex catalog is missing permission reviewer %s", codexReviewer)
	}
	return rows, nil
}

// ContextWindow reports capacity already advertised for the active model.
func (c *Client) ContextWindow() uint32 {
	if c.Connection != nil {
		return c.Connection.ModelMetadata(c.Model).ContextWindow
	}
	catalog := c.currentCatalog()
	if catalog == nil {
		return 0
	}
	return catalog.models[c.Model].ContextWindow
}
