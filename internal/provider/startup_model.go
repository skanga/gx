package provider

import (
	"fmt"
	"os"
	"path/filepath"

	"gx/internal/profile"
)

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
