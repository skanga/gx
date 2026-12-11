package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

type oauthConfig struct {
	Resource, Issuer, ClientID, ClientSecretEnv, ClientMetadataURL string
	Scopes                                                         []string
	CallbackPort                                                   uint16
}

var invalidOAuth = errors.New(`its "oauth" isn't valid`)
var oauthEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func parseOAuthConfig(raw json.RawMessage) (oauthConfig, error) {
	var config oauthConfig
	if raw == nil {
		return config, nil
	}
	fields, err := members(raw)
	if err != nil {
		return config, invalidOAuth
	}
	for _, field := range fields {
		var target *string
		switch field.name {
		case "resource":
			target = &config.Resource
		case "issuer":
			target = &config.Issuer
		case "client_id":
			target = &config.ClientID
		case "client_secret_env":
			target = &config.ClientSecretEnv
		case "client_metadata_url":
			target = &config.ClientMetadataURL
		case "callback_port":
			if json.Unmarshal(field.raw, &config.CallbackPort) != nil || config.CallbackPort == 0 {
				return config, invalidOAuth
			}
		case "scopes":
			var scopes []*string
			if json.Unmarshal(field.raw, &scopes) != nil || scopes == nil {
				return config, invalidOAuth
			}
			config.Scopes = make([]string, len(scopes))
			for i, scope := range scopes {
				if scope == nil {
					return config, invalidOAuth
				}
				config.Scopes[i] = *scope
			}
		}
		if target != nil && !bytes.Equal(field.raw, []byte("null")) {
			if json.Unmarshal(field.raw, target) != nil || strings.Trim(*target, " \t\r\n") == "" {
				return config, invalidOAuth
			}
		}
	}
	if config.ClientSecretEnv != "" && (config.ClientID == "" || !oauthEnvName.MatchString(config.ClientSecretEnv)) {
		return config, invalidOAuth
	}
	for _, rawURL := range []string{config.Resource, config.ClientMetadataURL} {
		if rawURL == "" {
			continue
		}
		if validateEndpoint(rawURL) != nil {
			return config, invalidOAuth
		}
		u, err := url.Parse(rawURL)
		if err != nil || len(u.Hostname()) > 254 || (strings.Contains(u.EscapedPath(), "%") && len(u.Path) > 4096) {
			return config, invalidOAuth
		}
	}
	if config.ClientMetadataURL != "" {
		u, _ := url.Parse(config.ClientMetadataURL)
		if u.Scheme != "https" || strings.Trim(u.Path, "/") == "" {
			return config, invalidOAuth
		}
	}
	return config, nil
}
