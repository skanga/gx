package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ParseEditorServers reads the ACP session inventory. Editor values are literal
// strings and never go through the profile's environment expansion.
func ParseEditorServers(raw json.RawMessage) ([]Server, error) {
	if raw == nil {
		return nil, nil
	}
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return nil, errors.New("mcpServers must be an array")
	}
	var servers []Server
	seen := map[string]bool{}
	for _, entry := range entries {
		var fields map[string]json.RawMessage
		if json.Unmarshal(entry, &fields) != nil || fields == nil {
			return nil, errors.New("Each mcpServers entry must be an object")
		}
		read := func(key string) string { var value string; _ = json.Unmarshal(fields[key], &value); return value }
		name := read("name")
		if name == "" {
			return nil, errors.New("MCP server name must be a non-empty string")
		}
		if seen[name] {
			return nil, fmt.Errorf("MCP server names must be unique: %s appears more than once", name)
		}
		seen[name] = true
		s := Server{Name: name, Source: "acp", Status: "not_started", required: true, label: "editor"}
		var meta struct {
			FX struct{ Shared, AlwaysLoaded json.RawMessage }
		}
		_ = json.Unmarshal(fields["_meta"], &meta)
		s.shared = string(meta.FX.Shared) != "false"
		s.alwaysLoaded = string(meta.FX.AlwaysLoaded) != "false"
		switch kind := read("type"); {
		case fields["type"] == nil:
			cmd := read("command")
			if !filepath.IsAbs(cmd) {
				return nil, errors.New("MCP server command must be an absolute executable path")
			}
			var args []*string
			if json.Unmarshal(fields["args"], &args) != nil || args == nil {
				return nil, errors.New("MCP server args must be an array of strings")
			}
			s.Transport, s.target, s.argv = "stdio", cmd, []string{cmd}
			for _, arg := range args {
				if arg == nil {
					return nil, errors.New("MCP server args must be an array of strings")
				}
				s.argv = append(s.argv, *arg)
			}
			var ok bool
			if s.env, ok = editorPairs(fields["env"], false); !ok {
				return nil, errors.New("MCP server env must be an array of name/value string entries")
			}
		case kind == "http" || kind == "sse":
			s.Transport, s.endpoint = kind, read("url")
			if validateEndpoint(s.endpoint) != nil {
				return nil, errors.New("MCP server url must be a valid HTTPS or explicit loopback HTTP endpoint")
			}
			var ok bool
			if s.headers, ok = editorPairs(fields["headers"], true); !ok {
				return nil, errors.New("MCP server headers must be valid unique name/value string entries")
			}
			if kind == "sse" {
				s.Status = "not_supported"
			}
		case kind == "acp":
			id := read("serverId")
			if len(id) == 0 || len(id) > 256 {
				return nil, errors.New("MCP server serverId must be a non-empty string of at most 256 bytes")
			}
			s.Transport, s.Status = "acp", "not_supported"
		default:
			return nil, errors.New("Unsupported MCP server transport")
		}
		if err := s.setIdentity(entry); err != nil {
			return nil, err
		}
		servers = append(servers, s)
	}
	return servers, nil
}

func editorPairs(raw json.RawMessage, headers bool) (map[string]string, bool) {
	var pairs []struct{ Name, Value *string }
	if json.Unmarshal(raw, &pairs) != nil || pairs == nil {
		return nil, false
	}
	values := map[string]string{}
	for _, pair := range pairs {
		if pair.Name == nil || *pair.Name == "" || pair.Value == nil {
			return nil, false
		}
		name := *pair.Name
		if headers {
			name = strings.ToLower(name)
			if _, dup := values[name]; dup || !validHTTPHeader(name, *pair.Value) {
				return nil, false
			}
		} else if strings.ContainsAny(name, "=\x00") || strings.ContainsRune(*pair.Value, 0) {
			return nil, false
		}
		values[name] = *pair.Value
	}
	return values, true
}
