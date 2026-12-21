package provider

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"gx/internal/model"
	"gx/internal/profile"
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
	definition, _ := json.Marshal(struct {
		Protocol, WorkingDir, BearerEnv string
		Command                         []string
	}{d.Protocol, d.WorkingDir, c.bearerEnvironment(), d.Command})
	return fmt.Sprintf("%s:v1:%x", key, sha256.Sum256(definition))
}

func (c *Client) bearerEnvironment() string {
	for _, send := range c.Connection.Sends {
		if strings.EqualFold(send.Header, "Authorization") {
			return send.Env
		}
	}
	return ""
}

// fx hashes the length-prefixed definition, including a mod's working directory.
func (c *Client) fxSessionConnectionID() string {
	d := c.Connection
	if d == nil {
		return ""
	}
	h := sha256.New()
	h.Write([]byte("fx-configured-provider-v1"))
	part := func(s string) {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(s))))
		h.Write([]byte(s))
	}
	part(d.Name)
	part(d.Protocol)
	part(d.BaseURL)
	bearer := c.bearerEnvironment()
	switch {
	case len(d.Command) > 0:
		part("command")
		h.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(d.Command))))
		for _, arg := range d.Command {
			part(arg)
		}
	case bearer != "":
		part("bearer")
		part(bearer)
	default:
		part("none")
	}
	if d.WorkingDir != "" {
		part(d.WorkingDir)
	}
	return fmt.Sprintf("%s:fx-v1:%x", d.Name, h.Sum(nil))
}

// The standalone chat client and an fx configured chat endpoint can share
// history when their protocol, endpoint and host-managed auth definition match.
func (c *Client) replayConnection() *Client {
	if c.Connection != nil {
		return c
	}
	if c.Protocol != "chat" {
		return nil
	}
	return &Client{Connection: &profile.ModProvider{Name: "chat", Protocol: "openai-chat-completions", BaseURL: c.baseURL()}}
}

// Use the native binding on a request-local copy only after the fx binding
// matches. A session can contain turns from several models and connections.
func (c *Client) projectFXConnection(history []model.Message, binding string) []model.Message {
	fx := c.fxSessionConnectionID()
	copied := false
	for i, m := range history {
		switch {
		case m.Chat != nil && m.Chat.Binding == fx && c.Connection.Protocol == "openai-chat-completions":
			replay := *m.Chat
			replay.Binding = binding
			m.Chat = &replay
		case m.Codex != nil && m.Codex.EndpointHash == fx && c.responses():
			replay := *m.Codex
			replay.EndpointHash = binding
			m.Codex = &replay
		case m.Anthropic != nil && m.Anthropic.Connection == fx && c.anthropic():
			replay := *m.Anthropic
			replay.Connection = binding
			m.Anthropic = &replay
		default:
			continue
		}
		if !copied {
			history = slices.Clone(history)
			copied = true
		}
		history[i] = m
	}
	return history
}

func (c *Client) SavedModel(s interface{ SavedModel(string) string }) string {
	id := s.SavedModel(c.SessionConnectionID())
	if id == "" && c.Connection != nil {
		return s.SavedModel(c.fxSessionConnectionID())
	}
	return id
}

func IsCustomSessionConnection(saved string) bool {
	name, binding, ok := strings.Cut(saved, ":")
	return ok && (strings.HasPrefix(binding, "fx-v1:") || name != "chat" && name != "codex" && name != "gateway")
}

// Restore named built-ins from imported fx sessions as well as bound gx connections.
func ShouldRestoreSessionConnection(saved, explicit string) bool {
	if OverridesSessionConnection(saved, explicit) {
		return false
	}
	name, _, _ := strings.Cut(saved, ":")
	switch name {
	case "gateway", "google", "codex", "grok", "chat", "copilot", "anthropic":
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
	if saved == candidate.Protocol && (saved == "gateway" || saved == "chat" || saved == "codex" || saved == "google" && candidate.google() || saved == "grok" && candidate.grok() || saved == "copilot" && candidate.copilot() || saved == "anthropic" && candidate.claudeCLI()) {
		return candidate, nil
	}
	if saved == candidate.SessionConnectionID() || saved == candidate.ConnectionID() || saved == candidate.fxSessionConnectionID() {
		return candidate, nil
	}
	if IsCustomSessionConnection(saved) {
		return nil, ErrConnectionChanged
	}
	return nil, errors.New("Saved provider connection is no longer configured")
}
