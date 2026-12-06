package profile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type GatewayRouting struct {
	Order  []string
	Strict *bool
}

// With overrides only the fields present in the higher-precedence layer.
// A non-nil empty order explicitly clears an inherited list.
func (r GatewayRouting) With(layer GatewayRouting) GatewayRouting {
	if layer.Order != nil {
		r.Order = layer.Order
	}
	if layer.Strict != nil {
		r.Strict = layer.Strict
	}
	return r
}

var providerSlug = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9-]{0,63}$")

func validProviderOrder(order []string) bool {
	if len(order) > 8 {
		return false
	}
	for i, s := range order {
		if !providerSlug.MatchString(s) || slices.Contains(order[:i], s) {
			return false
		}
	}
	return true
}

func ParseProviderOrder(raw string) ([]string, error) {
	var order []string
	for _, field := range strings.Split(raw, ",") {
		if slug := strings.Trim(field, " \t\r\n"); slug != "" {
			order = append(order, slug)
		}
	}
	if len(order) == 0 || !validProviderOrder(order) {
		return nil, errors.New("invalid provider order")
	}
	return order, nil
}

type RoutingSettings struct {
	ProviderOrder  json.RawMessage `json:"provider_order"`
	ProviderStrict json.RawMessage `json:"provider_strict"`
}

// Keep raw values for scoped inspection. fx skips a malformed routing layer
// as a unit when resolving an effective request.
func (raw RoutingSettings) Effective() GatewayRouting {
	var r GatewayRouting
	if raw.ProviderOrder != nil && (json.Unmarshal(raw.ProviderOrder, &r.Order) != nil || r.Order == nil || !validProviderOrder(r.Order)) {
		return GatewayRouting{}
	}
	if raw.ProviderStrict != nil && (json.Unmarshal(raw.ProviderStrict, &r.Strict) != nil || r.Strict == nil) {
		return GatewayRouting{}
	}
	return r
}

func RoutingEnvironment() GatewayRouting {
	order, _ := ParseProviderOrder(os.Getenv("GX_PROVIDER_ORDER"))
	r := GatewayRouting{Order: order}
	var v bool
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GX_PROVIDER_STRICT"))) {
	case "1", "on", "yes", "true":
		v = true
	case "0", "off", "no", "false":
		v = false
	default:
		return r
	}
	r.Strict = &v
	return r
}

func SavedRouting(storage, dir string) (GatewayRouting, error) {
	layers, err := readSettingsLayers(storage, dir)
	var routing GatewayRouting
	for _, layer := range layers {
		routing = routing.With(layer.Effective())
	}
	return routing, err
}

type RoutingLayer struct {
	Settings  RoutingSettings
	Origin    string
	File      string
	Workspace string
}

// Routing workspace overrides follow the canonical launch directory, which may
// be a subdirectory of the repository used for session storage.
func RoutingLayers(storage, cwd string, globalOnly, workspaceOnly bool) ([]RoutingLayer, error) {
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	var result []RoutingLayer
	if !globalOnly && !workspaceOnly {
		project, file, err := ProjectSettings(dir)
		if err != nil {
			return nil, err
		}
		if file != "" {
			result = append(result, RoutingLayer{Settings: RoutingSettings{project["provider_order"], project["provider_strict"]}, Origin: "project", File: file})
		}
	}
	layers, err := readSettingsLayers(storage, dir)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(storage, SettingsFile)
	if len(layers) > 0 {
		if !workspaceOnly {
			result = append(result, RoutingLayer{Settings: layers[0].RoutingSettings, Origin: "global", File: file})
		}
		if !globalOnly {
			result = append(result, RoutingLayer{Settings: layers[1].RoutingSettings, Origin: "workspace", Workspace: dir, File: file})
		}
	}
	return result, nil
}
