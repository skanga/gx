package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Decode only fields used by the selected transport. JSON null is not
// equivalent to omitting an optional setting.
type serverFields map[string]json.RawMessage

func (fields serverFields) optional(key string, dst any) bool {
	raw, ok := fields[key]
	return !ok || (string(raw) != "null" && json.Unmarshal(raw, dst) == nil)
}

func invalidField(key string) error {
	return fmt.Errorf("its %q isn't valid", key)
}

func (fields serverFields) strings(key string) (map[string]string, error) {
	raw, ok := fields[key]
	if !ok {
		return nil, nil
	}
	entries, err := members(raw)
	if err != nil {
		return nil, invalidField(key)
	}
	values := make(map[string]string, len(entries))
	for _, entry := range entries {
		var value string
		if entry.raw[0] != '"' || json.Unmarshal(entry.raw, &value) != nil {
			return nil, invalidField(key)
		}
		values[entry.name] = value
	}
	return values, nil
}

func (fields serverFields) command() ([]string, error) {
	bad := errors.New(`it needs a "command", with any "args" as strings`)
	var words []*string
	raw := fields["command"]
	switch {
	case len(raw) == 0:
		return nil, bad
	case raw[0] == '"':
		var program string
		if json.Unmarshal(raw, &program) != nil || !fields.optional("args", &words) {
			return nil, bad
		}
		words = append([]*string{&program}, words...)
	default:
		if json.Unmarshal(raw, &words) != nil || len(words) == 0 {
			return nil, bad
		}
	}
	args := make([]string, len(words))
	for i, word := range words {
		if word == nil {
			return nil, bad
		}
		args[i] = *word
	}
	return args, nil
}

type serverConfig struct {
	Type, URL, Cwd, Bearer    string
	Enabled, Shared, Required bool
	Timeout, OperationTimeout int64
	RestartLimit              uint8
	OAuth                     json.RawMessage
	Args                      []string
	Headers, HeaderEnv, Env   map[string]string
}

func decodeServer(data []byte) (serverConfig, error) {
	cfg := serverConfig{Type: "stdio", Enabled: true, Shared: true, RestartLimit: 1}
	entries, err := members(data)
	if err != nil {
		return cfg, errors.New("it isn't a JSON object")
	}
	fields := make(serverFields, len(entries))
	for _, e := range entries {
		fields[e.name] = e.raw
	}
	if !fields.optional("type", &cfg.Type) {
		return cfg, invalidField("type")
	}
	switch cfg.Type {
	case "stdio", "local":
		cfg.Type = "stdio"
	case "http", "streamable-http":
		cfg.Type = "http"
	case "sse":
	default:
		return cfg, invalidField("type")
	}
	for _, flag := range []struct {
		key string
		dst *bool
	}{{"enabled", &cfg.Enabled}, {"shared", &cfg.Shared}, {"required", &cfg.Required}} {
		if !fields.optional(flag.key, flag.dst) {
			return cfg, invalidField(flag.key)
		}
	}
	if cfg.Type != "stdio" {
		if !fields.optional("url", &cfg.URL) {
			return cfg, invalidField("url")
		}
		if err := validateEndpoint(cfg.URL); err != nil {
			return cfg, err
		}
	}
	for _, timeout := range []struct {
		key string
		dst *int64
	}{{"startup_timeout_ms", &cfg.Timeout}, {"operation_timeout_ms", &cfg.OperationTimeout}} {
		if fields[timeout.key] == nil {
			continue
		}
		var ms uint32
		if !fields.optional(timeout.key, &ms) || ms == 0 {
			return cfg, invalidField(timeout.key)
		}
		*timeout.dst = int64(ms)
	}
	if cfg.Type == "stdio" {
		if !fields.optional("restart_limit", &cfg.RestartLimit) {
			return cfg, invalidField("restart_limit")
		}
		if fields["type"] == nil && fields["url"] != nil {
			return cfg, errors.New(`it has a "url" but no "type"; add "type": "http"`)
		}
		cfg.Args, err = fields.command()
		if err != nil {
			return cfg, err
		}
		if !fields.optional("cwd", &cfg.Cwd) {
			return cfg, invalidField("cwd")
		}
	}
	env := "env"
	if fields["environment"] != nil {
		env = "environment"
	}
	cfg.Env, err = fields.strings(env)
	if err != nil {
		return cfg, invalidField("env")
	}
	if cfg.Type == "stdio" {
		return cfg, nil
	}
	cfg.Headers, err = fields.strings("headers")
	if err != nil {
		return cfg, invalidHeaders
	}
	cfg.HeaderEnv, err = fields.strings("header_env")
	if err != nil {
		return cfg, invalidHeaders
	}
	for header, name := range cfg.HeaderEnv {
		if strings.EqualFold(header, "Authorization") {
			return cfg, authorizationHeaderError
		}
		if !envName.MatchString(name) {
			return cfg, invalidHeaders
		}
	}
	if !fields.optional("bearer_token_env", &cfg.Bearer) || fields["bearer_token_env"] != nil && !envName.MatchString(cfg.Bearer) {
		return cfg, invalidField("bearer_token_env")
	}
	cfg.OAuth = fields["oauth"]
	return cfg, nil
}

var authorizationHeaderError = errors.New(`gx won't send its Authorization header; put the token in "bearer_token_env", or sign in with login`)

// Ignored settings belong in runtime notes. Status and doctor reserve
// configuration issues for entries the loader could not use.
func ignoredSettings(servers []Server, notes []string) []string {
	for _, s := range servers {
		if s.Source == "acp" || (!s.required && !s.nonDefaultRestart) {
			continue
		}
		label := s.label
		if s.Mod != "" {
			label = "$GX_HOME/mods/" + diagnosticName(s.Mod) + "/mod.json"
		}
		note := func(key string) {
			notes = append(notes, fmt.Sprintf(`%s server '%s' sets "%s", which gx ignores; remove it.`, label, diagnosticName(s.Name), key))
		}
		if s.required {
			note("required")
		}
		if s.nonDefaultRestart {
			note("restart_limit")
		}
	}
	return notes
}
