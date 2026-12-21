package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gx/internal/gateway"
	"gx/internal/googleauth"
	"gx/internal/profile"
)

var ErrUnknownConfiguredProvider = errors.New("unknown configured provider")

// MissingModelError identifies the startup failure in one-shot JSON responses.
type MissingModelError struct {
	Code    string
	message string
}

func (e *MissingModelError) Error() string { return e.message }

func (c *Client) MissingModel(storage, id string) *MissingModelError {
	if id != "" {
		return nil
	}
	const override = "or set a model for this run with --model or GX_MODEL"
	if c.Connection != nil {
		path := filepath.Join(storage, profile.SettingsFile)
		if os.Getenv("GX_HOME") != "" {
			path = "$GX_HOME/settings.json"
		}
		return &MissingModelError{"ConfiguredModelNotSelected", fmt.Sprintf("no model is selected for this connection; save one under %q in %s, %s", "models", path, override)}
	}
	var name string
	switch c.Protocol {
	case "codex":
		name = "Codex"
	case "grok":
		name = "Grok"
	default:
		return nil
	}
	return &MissingModelError{name + "ModelNotSelected", fmt.Sprintf("no %s model is selected; run `gx provider %s` to choose one, %s", name, c.Protocol, override)}
}

// CheckStartupModel checks the run override and saved preference before opening
// a fresh conversation or fetching a catalog. Resumes also have a session model.
func (c *Client) CheckStartupModel(storage string) error {
	if c.Model != "" || c.Connection == nil && c.Protocol != "codex" && c.Protocol != "grok" {
		return nil
	}
	id, err := profile.Model(storage, c.ConnectionID())
	if err != nil {
		return err
	}
	if missing := c.MissingModel(storage, id); missing != nil {
		return missing
	}
	return nil
}

// MissingCredentialHelp reports an absent local credential before ask records a
// turn. Damaged stores and failed refreshes retain their own error handling.
func (c *Client) MissingCredentialHelp(storage string) string {
	if c.Connection != nil {
		return c.configuredAuthStatus().Help
	}
	switch c.Protocol {
	case "copilot", "anthropic":
		return c.LocalAuth().Help
	case "codex":
		if c.APIKey == "" && c.LocalAuth().Source == "missing" {
			return "gx needs a Codex subscription login for this model. Run gx login codex."
		}
	case "grok":
		if _, err := gateway.LocalGrokCredential(); errors.Is(err, gateway.ErrGrokLoginRequired) {
			return "gx needs a Grok subscription login for this model. Run gx login grok."
		}
	case "google":
		has, err := googleauth.PlanStatus(c.GoogleCredentialSource)
		if errors.Is(err, googleauth.ErrPlanUnavailable) {
			return "Google AI Ultra plan is not signed in; no other credential was selected."
		}
		if err == nil && !has && c.APIKey == "" {
			source, err := gateway.GeminiKeyStatus(context.Background())
			if err == nil && source == "missing" {
				return "Gemini API key is unavailable. Set GEMINI_API_KEY; no other credential was selected."
			}
		}
	case "gateway":
		if c.LocalAuth().Source != "missing" {
			return ""
		}
		source, _ := profile.SavedCredentialSource(storage)
		switch source {
		case "vercel_oidc_token", "ai_gateway_api_key":
			name := strings.ToUpper(source)
			return fmt.Sprintf("%s is selected but unavailable. Set %s before starting gx; no other credential was selected.", name, name)
		case "fx_login":
			return "gx login is selected but unavailable. Run gx login to reconnect; no other credential was selected."
		case "stored_key":
			return "A stored API key is selected but unavailable. Start gx and open /provider to choose an available credential; no other credential was selected."
		}
		return "gx needs access to Vercel AI Gateway. Run gx login to sign in, gx login vercel --api-key to use an API key, or set AI_GATEWAY_API_KEY."
	}
	return ""
}
