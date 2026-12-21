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
		if c.HostCredentials {
			return sha256.Sum256([]byte(c.APIKey))
		}
		return gateway.LocalRequestAuth().Fingerprint()
	}
	if c.grok() && !c.HostCredentials {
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
func (c *Client) GatewayTurnEffort(ctx context.Context) string {
	if c.Protocol != "gateway" || model.GatewayCompactionVendor(c.requestModelID(ctx)) != "openai" {
		return ""
	}
	if wish := c.TurnSelection(ctx).Effort; wish != "" {
		return wish
	}
	return "auto"
}

func (c *Client) GatewayEffortLevels(ctx context.Context) ([]string, error) {
	caps, err := c.modelCapabilities(ctx, c.requestModelID(ctx))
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
		state := c.turnCatalog(ctx)
		if state != nil {
			state.mu.Lock()
			defer state.mu.Unlock()
			if catalog := c.currentCatalog(); catalog != nil {
				return catalog.models[id], nil
			}
			if state.failure != nil && time.Now().Before(state.retryAt) {
				return Capabilities{}, ctx.Err()
			}
		}
		if _, err := c.Models(ctx); err != nil {
			if state != nil && ctx.Err() == nil {
				state.failure = err
				state.delay = min(5*time.Minute, max(5*time.Second, 2*state.delay))
				state.retryAt = time.Now().Add(state.delay)
			}
			// Without advertised levels the provider chooses its default.
			// A later turn can retry the catalog independently.
			return Capabilities{}, ctx.Err()
		}
		if state != nil {
			state.failure = nil
			state.delay = 0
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
	if c.Connection == nil && !c.grok() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	credential := c.catalogCredential()
	var rows []CatalogModel
	var notice string
	var err error
	if c.Connection != nil {
		notice = ConfiguredModelsExplanation
		rows, _, err = c.loadConnectionModels(ctx, browse)
	} else if c.Protocol == "gateway" {
		rows, notice, err = c.gatewayModels(ctx, browse, credential)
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

type diagnosticCatalogKey struct{}

// DiagnosticCodexModels uses the saved access token as-is, even on a 401.
func (c *Client) DiagnosticCodexModels(ctx context.Context) ([]CatalogModel, error) {
	return c.ListCodexModels(context.WithValue(ctx, diagnosticCatalogKey{}, true))
}

// ListCodexModels classifies subscription discovery failures for the standalone CLI.
func (c *Client) ListCodexModels(ctx context.Context) ([]CatalogModel, error) {
	rows, err := c.Models(ctx)
	if err == nil {
		return rows, nil
	}
	var status interface{ HTTPStatus() int }
	switch {
	case errors.Is(err, context.Canceled):
		return nil, gateway.CatalogError("Cancelled")
	case errors.Is(err, ErrLoginRequired), errors.Is(err, errRefreshRejected):
		return nil, gateway.CatalogError("AuthenticationRejected")
	case errors.As(err, &status):
		switch code := status.HTTPStatus(); {
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			return nil, gateway.CatalogError("AuthenticationRejected")
		case code == http.StatusTooManyRequests:
			return nil, gateway.CatalogError("RateLimited")
		case code >= 500 && code < 600:
			return nil, gateway.CatalogError("GatewayUnavailable")
		}
	case errors.Is(err, errMalformedModelCatalog):
		return nil, gateway.CatalogError("MalformedResponse")
	case catalogTransportFailed(err), errors.Is(err, context.DeadlineExceeded):
		return nil, gateway.CatalogError("TransportFailure")
	}
	return nil, gateway.CatalogError("Unavailable")
}

func (c *Client) fetchModels(ctx context.Context) ([]CatalogModel, error) {
	if c.claudeCLI() {
		if err := c.checkClaude(ctx); err != nil {
			return nil, err
		}
		var rows []CatalogModel
		for _, id := range []string{"auto", "sonnet", "opus", "haiku"} {
			rows = append(rows, CatalogModel{ID: id, Source: "anthropic"})
		}
		return rows, nil
	}
	if c.copilot() {
		if c.HostCredentials {
			return nil, errors.New("Copilot requires local GitHub Copilot CLI authentication")
		}
		return copilotModels(ctx)
	}
	if c.Protocol == "grok" {
		var entries []gateway.CatalogEntry
		var err error
		if c.HostCredentials {
			entries, err = gateway.FetchHostGrokCatalog(ctx, c.httpClient())
		} else {
			entries, err = gateway.FetchGrokCatalog(ctx)
		}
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
		rows, _, err := c.ListGoogleModels(ctx)
		return rows, err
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
		return nil, errMalformedModelCatalog
	}
	if c.Connection != nil {
		return configuredCatalogRows(b)
	}
	var rows []CatalogModel
	if c.Protocol == "codex" {
		rows, err = codexModels(b)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errMalformedModelCatalog, err)
		}
	} else {
		rows, err = chatModels(b)
	}
	if err != nil {
		return nil, err
	}
	return rows, nil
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

// Codex exposes metadata only for API-supported, listed models. A hidden
// model's private metadata can have a different shape from a public entry.
func codexModels(b []byte) ([]CatalogModel, error) {
	var catalog struct{ Models []json.RawMessage }
	if err := json.Unmarshal(b, &catalog); err != nil || catalog.Models == nil || len(catalog.Models) > 128 {
		return nil, errors.New("invalid Codex model catalog")
	}
	var rows []CatalogModel
	hasReviewer := false
	for _, raw := range catalog.Models {
		var listing struct {
			Visibility string
			Supported  *bool `json:"supported_in_api"`
		}
		if json.Unmarshal(raw, &listing) != nil || listing.Supported == nil || listing.Visibility == "" {
			return nil, errors.New("missing Codex model visibility or API support")
		}
		if !*listing.Supported || listing.Visibility != "list" {
			continue
		}
		row, err := codexModelEntry(raw)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
		if row.ID == codexReviewer {
			hasReviewer = true
		}
	}
	if !hasReviewer {
		return nil, fmt.Errorf("Codex catalog is missing permission reviewer %s", codexReviewer)
	}
	return rows, nil
}

func codexModelEntry(raw json.RawMessage) (CatalogModel, error) {
	var m struct {
		Slug          string
		ContextWindow uint32          `json:"context_window"`
		MaxOutput     uint32          `json:"max_output_tokens"`
		Modalities    json.RawMessage `json:"input_modalities"`
		Tiers         json.RawMessage `json:"additional_speed_tiers"`
		Levels        json.RawMessage `json:"supported_reasoning_levels"`
	}
	if json.Unmarshal(raw, &m) != nil || !validModelID(m.Slug) || strings.Contains(m.Slug, " ") {
		return CatalogModel{}, errors.New("invalid Codex model entry")
	}
	image, err := codexListContains(m.Modalities, "image")
	if err != nil {
		return CatalogModel{}, err
	}
	fast, err := codexListContains(m.Tiers, "fast")
	if err != nil {
		return CatalogModel{}, err
	}
	var levels []struct{ Effort string }
	if m.Levels != nil && (json.Unmarshal(m.Levels, &levels) != nil || levels == nil || len(levels) > 16) {
		return CatalogModel{}, errors.New("invalid Codex reasoning levels")
	}
	caps := &Capabilities{ImageInput: &image, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutput, Efforts: make([]string, 0, len(levels)), Fast: fast}
	for _, level := range levels {
		effort, err := model.ParseEffort(level.Effort)
		if err != nil {
			return CatalogModel{}, errors.New("invalid Codex model effort")
		}
		caps.Efforts = append(caps.Efforts, effort)
	}
	return CatalogModel{ID: m.Slug, Source: "Codex", Capabilities: caps}, nil
}

func codexListContains(raw json.RawMessage, value string) (bool, error) {
	if raw == nil {
		return false, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > 32 {
		return false, errors.New("invalid Codex model capability list")
	}
	for _, item := range items {
		var name *string
		if json.Unmarshal(item, &name) != nil || name == nil {
			return false, errors.New("invalid Codex model capability")
		}
		if *name == value {
			return true, nil
		}
	}
	return false, nil
}

// ContextWindow reports capacity already advertised for the active model.
func (c *Client) ContextWindow() uint32 { return c.ContextWindowFor(c.TurnModel()) }

func (c *Client) ContextWindowFor(id string) uint32 {
	if c.Connection != nil {
		return c.Connection.ModelMetadata(id).ContextWindow
	}
	catalog := c.currentCatalog()
	if catalog == nil {
		return 0
	}
	return catalog.models[id].ContextWindow
}

// ModelOptionError identifies an explicit SDK option that the selected model cannot serve.
type ModelOptionError struct {
	Code       string `json:"code"`
	Model      string `json:"model"`
	Capability string `json:"capability"`
	message    string
}

func (e *ModelOptionError) Error() string { return e.message }

func (c *Client) ValidateSDKOptions(ctx context.Context, effort string, fast, ultra bool) error {
	return c.validateOptions(ctx, effort, fast, ultra, nil, nil)
}

// ValidateEditorOptions resolves the startup model from the same catalog used
// for validation. The caller owns this temporary initialization client.
func (c *Client) ValidateEditorOptions(ctx context.Context, effort string, fast, ultra bool, startup *GatewayStartup, initial *EditorCatalog) error {
	return c.validateOptions(ctx, effort, fast, ultra, startup, initial)
}

func (c *Client) validateOptions(ctx context.Context, effort string, fast, ultra bool, startup *GatewayStartup, initial *EditorCatalog) error {
	reject := func(capability, message string) error {
		return &ModelOptionError{"LIBFX_MODEL_UNSUPPORTED_" + strings.ToUpper(capability), c.Model, capability, message}
	}
	namedEffort := effort != "" && effort != "auto"
	// Plain chat endpoints have no standard capability catalog. Custom
	// connections carry their model declarations in the host configuration.
	if (namedEffort || fast || ultra && c.Protocol == "gateway") && (c.Connection != nil || c.Protocol == "codex" || c.Protocol == "gateway") {
		var caps Capabilities
		known := true
		if c.Connection != nil {
			caps = connectionCapabilities(c.Connection.ModelMetadata(c.Model))
		} else {
			rows, err := initial.Models(ctx, c)
			if startup != nil && c.Protocol == "gateway" && c.Model == "" {
				var covered bool
				c.Model, covered = startup.EditorModel(ctx, c, rows)
				if covered {
					ultra = false
				}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			catalog := c.currentCatalog()
			known = err == nil && catalog != nil
			if known {
				caps = catalog.models[c.Model]
			}
		}
		if known && namedEffort && !slices.Contains(caps.Efforts, effort) {
			message := "Reasoning effort is unavailable for the active model"
			if len(caps.Efforts) != 0 {
				message = fmt.Sprintf("Reasoning effort %q is not available for model %q (available: %s)", effort, c.Model, strings.Join(caps.Efforts, ", "))
			}
			return reject("effort", message)
		}
		if known && fast && !caps.Fast && !strings.HasSuffix(c.Model, "-fast") {
			return reject("fast", fmt.Sprintf("Fast mode is not available for model %q", c.Model))
		}
		if ultra && c.Protocol == "gateway" && !known {
			return reject("ultrafast", "Ultrafast mode requires a verified Gateway model catalog")
		}
		if ultra && c.Protocol == "gateway" && (!caps.Ultrafast || !strings.HasPrefix(c.Model, "openai/")) {
			return reject("ultrafast", fmt.Sprintf("Ultrafast mode is not available for model %q", c.Model))
		}

	}
	if ultra && c.Protocol != "gateway" {
		return reject("ultrafast", "Ultrafast mode is unavailable for the selected provider")
	}
	return nil
}
