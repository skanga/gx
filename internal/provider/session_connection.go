package provider

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	ErrConnectionChanged = errors.New("This session's custom connection changed in ~/.gx/settings.json after the session was saved: its protocol, base_url, or auth. Change it back, or start a new session.")
	ErrConnectionRemoved = errors.New("This session's custom connection is no longer in ~/.gx/settings.json or an installed mod. Add it back, or start a new session.")
)

// SessionConnectionID binds history to the connection that received it. Model
// preferences use ConnectionID so changing a helper does not lose preferences.
func (c *Client) SessionConnectionID() string {
	key := c.ConnectionID()
	d := c.Connection
	if d == nil {
		return key
	}
	// Hash the credential source, never the resolved token or helper output.
	var bearer string
	for _, send := range d.Sends {
		if strings.EqualFold(send.Header, "Authorization") {
			bearer = send.Env
			break
		}
	}
	definition, _ := json.Marshal(struct {
		Protocol, WorkingDir, BearerEnv string
		Command                         []string
	}{d.Protocol, d.WorkingDir, bearer, d.Command})
	return fmt.Sprintf("%s:v1:%x", key, sha256.Sum256(definition))
}

func IsCustomSessionConnection(saved string) bool {
	name, _, ok := strings.Cut(saved, ":")
	return ok && name != "chat" && name != "codex" && name != "gateway"
}

// Restore named built-ins from imported fx sessions as well as bound gx connections.
func ShouldRestoreSessionConnection(saved, explicit string) bool {
	if OverridesSessionConnection(saved, explicit) {
		return false
	}
	switch saved {
	case "gateway", "google", "codex", "grok", "chat":
		return true
	}
	return IsCustomSessionConnection(saved)
}

// An explicit provider change on resume uses the newly selected connection.
func OverridesSessionConnection(saved, explicit string) bool {
	name, _, _ := strings.Cut(saved, ":")
	return saved != "" && explicit != "" && explicit != name
}

// RestoreSessionClient accepts older gx sessions with an endpoint-only binding.
func RestoreSessionClient(saved string, current *Client, names []string, factory func(string) *Client) (*Client, error) {
	if saved == "" {
		return current, nil
	}
	name, _, _ := strings.Cut(saved, ":")
	candidate := current
	if name != current.Protocol {
		if factory == nil || !slices.Contains(names, name) {
			if IsCustomSessionConnection(saved) {
				return nil, ErrConnectionRemoved
			}
			return nil, errors.New("Saved provider connection is no longer configured")
		}
		candidate = factory(name)
	}
	// Imported fx sessions identify built-in providers by name.
	if saved == candidate.Protocol && (saved == "gateway" || saved == "chat" || saved == "codex" || saved == "google" && candidate.google() || saved == "grok" && candidate.grok()) {
		return candidate, nil
	}
	if saved == candidate.SessionConnectionID() || saved == candidate.ConnectionID() {
		return candidate, nil
	}
	if IsCustomSessionConnection(saved) {
		return nil, ErrConnectionChanged
	}
	return nil, errors.New("Saved provider connection is no longer configured")
}
