package provider

import (
	"os"
	"strings"
)

// ConnectionStatus is a local snapshot shared by the CLI and the terminal panel.
type ConnectionStatus struct {
	Name, Endpoint, ConnectedLabel string
	Auth                           AuthStatus
	Connected                      []string
}

func (c *Client) Status(newClient func(string) *Client) ConnectionStatus {
	var s ConnectionStatus
	s.Name = c.Protocol
	if c.Connection != nil {
		s.Endpoint = c.Connection.DeclaredEndpoint()
	} else {
		switch c.Protocol {
		case "codex":
			s.Name = "Codex subscription"
		case "grok":
			s.Name = "Grok subscription"
		case "google":
			s.Name = "Google"
		case "gateway":
			s.Name = ""
			s.Auth = c.LocalAuth()
			return s
		case "chat":
			s.Endpoint = c.EndpointOrigin()
		}
	}
	s.Auth = c.LocalAuth()
	s.Connected = []string{}
	var labels []string
	if c.Connection != nil {
		// Extra request headers are checked when sending, independently of auth.
		s.Auth = c.configuredAuthStatus()
		if s.Auth.Help == "" {
			s.Connected = append(s.Connected, c.Protocol)
			labels = append(labels, c.Protocol)
		}
	}
	for _, account := range []struct{ protocol, id, label string }{{"chat", "chat", "chat"}, {"gateway", "vercel-ai-gateway", "Vercel AI Gateway"}, {"codex", "codex", "Codex"}, {"grok", "grok", "Grok"}, {"google", "google", "Google"}} {
		if account.protocol == "chat" && c.Protocol != "chat" || c.Connection != nil && (account.protocol == "gateway" || account.protocol == "chat") {
			continue
		}
		state := s.Auth
		if account.protocol != c.Protocol {
			if newClient == nil {
				continue
			}
			other := newClient(account.protocol)
			if other == nil {
				continue
			}
			if account.protocol != "gateway" {
				// Check only the stored account, independently of other providers' run overrides.
				other = &Client{Protocol: other.Protocol, AuthPath: other.AuthPath, GoogleCredentialSource: other.GoogleCredentialSource}
			}
			state = other.LocalAuth()
		}
		if state.Refreshable || state.Source == "API key" || state.Source == "stored API key" || state.Source == "Vercel OIDC" || state.Source == "Vercel login" {
			s.Connected = append(s.Connected, account.id)
			labels = append(labels, account.label)
		}
	}
	s.ConnectedLabel = strings.Join(labels, ", ")
	if s.ConnectedLabel == "" {
		s.ConnectedLabel = "none"
	}
	return s
}

func (c *Client) configuredAuthStatus() AuthStatus {
	if name := c.bearerEnvironment(); name != "" && strings.TrimSpace(os.Getenv(name)) == "" {
		return AuthStatus{Source: "missing", Help: "The configured provider credential is unavailable. Check the connection's auth in ~/.gx/settings.json; no other provider was selected."}
	}
	return AuthStatus{Source: "configured provider"}
}
