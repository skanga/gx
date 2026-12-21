package acp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/agent"
	"gx/internal/gateway"
	"gx/internal/hooks"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
)

type launchCatalogKey struct{}

func LaunchCatalog(ctx context.Context) *provider.EditorCatalog {
	initial, _ := ctx.Value(launchCatalogKey{}).(*provider.EditorCatalog)
	return initial
}

func (s *server) prepareSessionModel(ctx context.Context, v *active, fresh bool) *rpcError {
	client, ok := v.a.Provider.(*provider.Client)
	if !ok || client.Connection != nil || client.Protocol == "chat" {
		return nil
	}
	if !s.embeddedClient && s.opts.NewProvider != nil {
		s.stopPrompt(new(agent.SessionSwitch))
		if s.refreshCatalog(ctx, v, client) {
			return &rpcError{-32800, "Request cancelled"}
		}
	}
	if !fresh || client.Protocol != "gateway" || client.Model != "" || s.opts.GatewayStartup == nil {
		return nil
	}
	name, paid := s.opts.GatewayStartup.EditorModel(ctx, client, v.catalog)
	if paid {
		standard := false
		if err := v.a.Session.SetModelSpeed(client.SessionConnectionID(), name, "", &standard, &standard, ""); err != nil {
			return &rpcError{-32603, "Failed to persist session model"}
		}
		v.a.EditorUltrafastOverride.Store(nil)
	}
	client.Model = name
	return nil
}

// A cancelled first lookup stops session creation. Later refreshes are
// optional, so callers can still return the existing options and retry later.
func (s *server) refreshCatalog(ctx context.Context, v *active, client *provider.Client) bool {
	if v.a.EditorChildrenWorking() {
		s.trace.Line("acp", "event=model_catalog_refresh_skipped session=%s reason=subagents_working", v.a.Session.ID())
		return false
	}
	key := client.EditorCatalogKey()
	if v.catalogKey != (provider.EditorCatalogKey{}) && v.catalogKey != key {
		v.catalog = nil
		v.catalogChecked = time.Time{}
	}
	if time.Since(v.catalogChecked) < time.Minute {
		return false
	}
	var rows []provider.CatalogModel
	var err error
	load := func(wait context.Context) {
		rows, err = s.initialCatalog.Models(wait, client)
	}
	if s.input != nil && !s.embeddedClient && client.Connection == nil && client.Protocol != "chat" {
		if s.input.watch(ctx, load) {
			s.trace.Line("acp", "event=model_catalog_refresh_cancelled session=%s", v.a.Session.ID())
			return true
		}
	} else {
		load(ctx)
	}
	if key != client.EditorCatalogKey() {
		v.catalog = nil
		v.catalogChecked = time.Time{}
		return false
	}
	v.catalogKey = key
	if err == nil {
		v.catalog = rows
	}
	v.catalogChecked = time.Now()
	return false
}

func (s *server) configOptions(ctx context.Context, v *active) (object, []object) {
	modes, mode := modeOptions(v.a.PermissionMode())
	client, ok := v.a.Provider.(*provider.Client)
	if ok && s.opts.NewProvider == nil && client.HostCredentials && client.Protocol == "gateway" && client.UltrafastMode != nil && client.UltrafastMode() {
		return modes, append(mode, speedOption("ultrafast", true))
	}
	if !ok || s.opts.NewProvider == nil {
		return modes, mode
	}
	providers := make([]object, 0, len(s.opts.ProviderNames))
	for _, id := range s.opts.ProviderNames {
		name := id
		switch id {
		case "gateway":
			name = "Vercel AI Gateway"
		case "anthropic":
			name = "Claude Code"
		case "copilot":
			name = "GitHub Copilot"
		case "codex":
			name = "Codex subscription"
		case "google":
			name = "Google"
		case "grok":
			name = "Grok subscription"
		case "chat":
			name = "OpenAI-compatible chat"
		}
		providers = append(providers, object{"value": id, "name": name})
	}
	s.refreshCatalog(ctx, v, client)
	var ids []string
	for _, row := range v.catalog {
		ids = append(ids, row.ID)
	}
	if client.Model != "" && !slices.Contains(ids, client.Model) {
		ids = append(ids, client.Model)
	}
	models := make([]object, 0, len(ids))
	for _, id := range ids {
		models = append(models, object{"value": id, "name": id})
	}
	options := append([]object{
		{"id": "provider", "name": "Provider", "category": "model_config", "type": "select", "currentValue": client.Protocol, "options": providers},
		{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": client.Model, "options": models},
	}, mode...)
	caps := routeCapabilities(v.catalog, client, client.Model)
	if len(caps.Efforts) > 0 {
		choices := []object{{"value": "auto", "name": "default"}}
		for _, level := range caps.Efforts {
			if level != "auto" {
				choices = append(choices, object{"value": level, "name": level})
			}
		}
		options = append(options, object{"id": "effort", "name": "Reasoning Effort", "description": "Controls how much the model thinks before responding", "category": "thought_level", "type": "select", "currentValue": model.EffectiveEffort(caps.Efforts, v.a.Session.ReasoningEffort()), "options": choices})
	}
	for _, speed := range []string{"fast", "ultrafast"} {
		if speed == "fast" && !caps.Fast || speed == "ultrafast" && !caps.Ultrafast {
			continue
		}
		current := editorFastMode(v, client)
		if speed == "ultrafast" {
			current = v.a.EditorUltrafastMode()
		}
		options = append(options, speedOption(speed, current))
	}
	return modes, options
}

func speedOption(speed string, current bool) object {
	label := "Fast Mode"
	if speed == "ultrafast" {
		label = "Ultrafast Mode"
	}
	return object{"id": speed, "name": label, "category": "model_config", "type": "select", "currentValue": strconv.FormatBool(current), "options": []object{{"value": "false", "name": "off"}, {"value": "true", "name": "on"}}}
}

func editorFastMode(v *active, c *provider.Client) bool {
	return !v.a.EditorUltrafastMode() && configuredFastMode(v, c)
}

func configuredFastMode(v *active, c *provider.Client) bool {
	if c.FastMode != nil {
		return c.FastMode()
	}
	return v.a.Session.FastMode(nil, false)
}

func routeCapabilities(rows []provider.CatalogModel, c *provider.Client, id string) provider.Capabilities {
	var caps provider.Capabilities
	for _, row := range rows {
		if row.ID == id && row.Capabilities != nil {
			caps = *row.Capabilities
			break
		}
	}
	if c.Connection != nil {
		caps.Efforts = c.Connection.ModelMetadata(id).EffortNames()
	}
	caps.Ultrafast = caps.Ultrafast && c.Protocol == "gateway" && strings.HasPrefix(id, "openai/")
	return caps
}

func (s *server) checkConfigChange(ctx context.Context, v *active, source, key, oldValue, newValue string) *rpcError {
	if oldValue == newValue {
		return nil
	}
	refusal, notices := v.a.ConfigChange(ctx, source, key, oldValue, newValue)
	return s.reportChange(v, refusal, notices)
}

func (s *server) reportChange(v *active, refusal string, notices []hooks.Notice) *rpcError {
	if s.notices {
		for _, n := range notices {
			severity, text := "warning", "Hook "+n.Text
			if n.Kind == "cut" {
				severity = "info"
			}
			if n.Kind == "message" {
				severity, text = "info", "Hook "+n.ID+": "+n.Text
			}
			if err := s.update(v.a.Session.ID(), object{"sessionUpdate": "notice", "severity": severity, "title": gateway.SafeLine(text)}); err != nil {
				return &rpcError{-32603, err.Error()}
			}
		}
	}
	if refusal != "" {
		return &rpcError{-32602, refusal}
	}
	return nil
}

func (s *server) selectConfig(ctx context.Context, v *active, key, value string) (*provider.ModelOptionError, *rpcError) {
	c, ok := v.a.Provider.(*provider.Client)
	if !ok {
		return nil, &rpcError{-32602, "Unknown config option"}
	}
	caps := routeCapabilities(v.catalog, c, c.Model)
	var err error
	switch key {
	case "effort":
		level, parseErr := model.ParseEffort(value)
		if parseErr != nil {
			return nil, &rpcError{-32602, "Invalid reasoning effort"}
		}
		if len(caps.Efforts) == 0 {
			return nil, &rpcError{-32602, "Reasoning effort is unavailable for the active model"}
		}
		if level != "auto" && !slices.Contains(caps.Efforts, level) {
			return nil, &rpcError{-32602, "Reasoning effort is not available for the active model"}
		}
		current := v.a.Session.ReasoningEffort()
		if current == "" {
			current = "auto"
		}
		if issue := s.checkConfigChange(ctx, v, "effort", "effort", current, level); issue != nil {
			return nil, issue
		}
		err = v.a.Session.SetEffort(level)
	case "fast", "ultrafast":
		label, supported := "Fast", caps.Fast
		if key == "ultrafast" {
			label, supported = "Ultrafast", caps.Ultrafast
		}
		enabled := value == "true"
		if !enabled && value != "false" {
			return nil, &rpcError{-32602, label + " mode must be true or false"}
		}
		if enabled && !supported {
			detail := &provider.ModelOptionError{Code: "LIBFX_MODEL_UNSUPPORTED_" + strings.ToUpper(key), Model: c.Model, Capability: key}
			return detail, &rpcError{-32602, fmt.Sprintf(`%s mode is not available for model "%s"`, label, c.Model)}
		}
		current := editorFastMode(v, c)
		if key == "ultrafast" {
			current = v.a.EditorUltrafastMode()
		}
		if current != enabled {
			oldValue, newValue := "off", "on"
			if !enabled {
				oldValue, newValue = "on", "off"
			}
			if issue := s.checkConfigChange(ctx, v, "settings", key+"_mode", oldValue, newValue); issue != nil {
				return nil, issue
			}
		}
		if key == "fast" {
			err = v.a.Session.SetFast(enabled, profile.FastBinding(c.ConnectionID(), c.Model))
		} else {
			err = v.a.Session.SetUltrafast(enabled)
		}
		if err == nil && (key == "ultrafast" || enabled) {
			v.a.EditorUltrafastOverride.Store(nil)
		}
	default:
		return nil, s.selectRoute(ctx, v, key, value)
	}
	if err != nil {
		return nil, &rpcError{-32603, err.Error()}
	}
	return nil, nil
}

func validModel(id string) bool {
	return len(id) > 0 && len(id) <= 1024 && utf8.ValidString(id) && id[0] != ' ' && id[len(id)-1] != ' ' && strings.IndexFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}

// Report catalog failures using the status alone. Provider response bodies can
// contain account details and must stay out of both the editor and its trace.
func (s *server) catalogError(target *provider.Client, err error) *rpcError {
	var response interface{ HTTPStatus() int }
	if target.Protocol != "codex" || target.Connection != nil || !errors.As(err, &response) {
		return &rpcError{-32600, err.Error()}
	}
	status := response.HTTPStatus()
	category := "http_status"
	message := "Codex subscription refused the model list request (HTTP %d)."
	switch {
	case status == http.StatusUnauthorized:
		category = "authentication"
		message = "Codex subscription did not accept the sign-in for its model list (HTTP %d). Sign in again, then switch again."
		if target.APIKey != "" {
			message = "Codex subscription did not accept the API key for its model list (HTTP %d). Check the API key, then switch again."
		}
	case status == http.StatusForbidden:
		category = "authentication"
		message = "Codex subscription refused access to its model list (HTTP %d). Check that this account or team can use Codex subscription, then switch again."
	case status == http.StatusTooManyRequests:
		category = "rate_limited"
		message = "Codex subscription is busy (HTTP %d), so gx could not load its model list. Try again in a moment."
	case status >= 500 && status < 600:
		category = "gateway_unavailable"
		message = "Codex subscription did not answer (HTTP %d), so gx could not load its model list. Try again in a moment."
	}
	s.trace.Line("provider", "acp catalog rejected provider=codex category=%s http_status=%d", category, status)
	return &rpcError{-32600, fmt.Sprintf(message, status)}
}

func (s *server) selectRoute(ctx context.Context, v *active, key, value string) *rpcError {
	client, ok := v.a.Provider.(*provider.Client)
	if !ok || s.opts.NewProvider == nil || key != "model" && key != "provider" {
		return &rpcError{-32602, "Unknown config option"}
	}
	target := client
	selected := value
	catalog := v.catalog
	if key == "provider" {
		if !profile.ValidProviderName(value) {
			return &rpcError{-32602, "Invalid provider"}
		}
		value = profile.CanonicalProvider(value)
		if !slices.Contains(s.opts.ProviderNames, value) {
			return &rpcError{-32602, "Unknown or changed configured provider"}
		}
		if value == client.Protocol {
			return nil
		}
		target = s.opts.NewProvider(value)
		target.Routing = client.Routing
	} else if !validModel(value) {
		return &rpcError{-32602, "Invalid session model"}
	}
	if err := target.CheckSelectionAuth(ctx); err != nil {
		if help := target.MissingCredentialHelp(s.opts.Storage); help != "" {
			return &rpcError{-32600, help}
		}
		return &rpcError{-32600, err.Error()}
	}
	if key == "provider" {
		rows, err := target.Models(ctx)
		if err != nil {
			return s.catalogError(target, err)
		}
		catalog = rows
		saved, err := profile.WorkspaceModel(s.opts.Storage, v.a.Workspace.Root, target.ConnectionID())
		if err != nil {
			return &rpcError{-32603, err.Error()}
		}
		if target.Connection != nil {
			if saved == "" {
				return &rpcError{-32600, "Configure a model for the selected provider"}
			}
			selected = saved
		} else if len(catalog) == 0 {
			return &rpcError{-32600, "Provider returned no supported models"}
		} else if slices.ContainsFunc(catalog, func(row provider.CatalogModel) bool { return row.ID == saved }) {
			selected = saved
		} else {
			selected = catalog[0].ID
		}
	} else if target.Connection == nil && (target.Protocol == "codex" || (target.Protocol == "copilot" || target.Protocol == "anthropic") || target.Protocol == "grok" || target.Protocol == "google") {
		s.refreshCatalog(ctx, v, target)
		catalog = v.catalog
		if !slices.ContainsFunc(catalog, func(row provider.CatalogModel) bool { return row.ID == value }) {
			return &rpcError{-32602, "Model is not available for the active provider"}
		}
	}
	if !validModel(selected) {
		return &rpcError{-32602, "Invalid session model"}
	}
	oldModel := client.Model
	switchingModel := key == "model" && oldModel != selected && v.a.Profile != ""
	if switchingModel {
		outcome, refusal := v.a.ModelSwitch(ctx, "PreModelSwitch", oldModel, selected)
		if issue := s.reportChange(v, refusal, outcome.Notices); issue != nil {
			return issue
		}
		if err := ctx.Err(); err != nil {
			return &rpcError{-32603, err.Error()}
		}
	}
	caps := routeCapabilities(catalog, target, selected)
	var fast *bool
	if configuredFastMode(v, client) {
		fast = &caps.Fast
	}
	// A process override can mask a saved speed until the next resume.
	ultra := caps.Ultrafast && v.a.Session.UltrafastMode(nil)
	dropUltra := v.a.EditorUltrafastMode() && !caps.Ultrafast
	if err := v.a.Session.SetModelSpeed(target.SessionConnectionID(), selected, "", fast, &ultra, profile.FastBinding(target.ConnectionID(), selected)); err != nil {
		return &rpcError{-32603, "Failed to persist session model"}
	}
	if dropUltra {
		v.a.EditorUltrafastOverride.Store(nil)
	}
	target.Model = selected
	if target != client {
		target.ReasoningEffort = client.ReasoningEffort
		target.FastMode = client.FastMode
		target.UltrafastMode = client.UltrafastMode
		v.a.Provider = target
	}
	v.catalog = catalog
	if key == "provider" {
		v.catalogKey = target.EditorCatalogKey()
		v.catalogChecked = time.Now()
	}
	if switchingModel {
		outcome, _ := v.a.ModelSwitch(ctx, "PostModelSwitch", oldModel, selected)
		if outcome.Context != nil && ctx.Err() == nil {
			v.a.QueueModelSwitchContext(*outcome.Context)
		}
		return s.reportChange(v, "", outcome.Notices)
	}
	return nil
}
