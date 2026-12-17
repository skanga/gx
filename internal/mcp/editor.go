package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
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

	for _, entry := range entries {
		var fields map[string]json.RawMessage
		if json.Unmarshal(entry, &fields) != nil || fields == nil {
			return nil, errors.New("Each mcpServers entry must be an object")
		}
		read := func(key string) string { var value string; _ = json.Unmarshal(fields[key], &value); return value }
		if fields["name"] == nil {
			return nil, errors.New("Each MCP server requires name")
		}
		name := read("name")
		if name == "" {
			return nil, errors.New("MCP server name must be a non-empty string")
		}
		s := Server{Name: name, Source: "acp", Status: "not_started", required: true, label: "editor"}
		var meta map[string]json.RawMessage
		var preferences map[string]json.RawMessage
		_ = json.Unmarshal(fields["_meta"], &meta)
		_ = json.Unmarshal(meta["fx"], &preferences)
		s.shared = string(preferences["shared"]) != "false"
		s.alwaysLoaded = string(preferences["alwaysLoaded"]) != "false"
		switch kind := read("type"); {
		case fields["type"] == nil:
			if fields["command"] == nil {
				return nil, errors.New("Each stdio MCP server requires command")
			}
			cmd := read("command")
			if cmd == "" {
				return nil, errors.New("MCP server command must be a non-empty string")
			}
			if !filepath.IsAbs(cmd) {
				return nil, errors.New("MCP server command must be an absolute executable path")
			}
			if fields["args"] == nil {
				return nil, errors.New("Each stdio MCP server requires args")
			}
			if fields["env"] == nil {
				return nil, errors.New("Each stdio MCP server requires env")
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
			if fields["url"] == nil {
				return nil, errors.New("Each HTTP MCP server requires url")
			}
			s.Transport, s.endpoint = kind, read("url")
			if validateEndpoint(s.endpoint) != nil {
				return nil, errors.New("MCP server url must be a valid HTTPS or explicit loopback HTTP endpoint")
			}
			var ok bool
			if fields["headers"] == nil {
				return nil, errors.New("Each HTTP MCP server requires headers")
			}
			if s.headers, ok = editorPairs(fields["headers"], true); !ok {
				return nil, errors.New("MCP server headers must be valid unique name/value string entries")
			}
			if kind == "sse" {
				s.Status = "not_supported"
			}
		case kind == "acp":
			if fields["serverId"] == nil {
				return nil, errors.New("Each ACP MCP server requires serverId")
			}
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
	seen := map[string]bool{}
	for _, server := range servers {
		if seen[server.Name] {
			return nil, fmt.Errorf("MCP server names must be unique: %s appears more than once", server.Name)
		}
		seen[server.Name] = true
	}
	return servers, nil
}

func editorPairs(raw json.RawMessage, headers bool) (map[string]string, bool) {
	var pairs []map[string]json.RawMessage
	if json.Unmarshal(raw, &pairs) != nil || pairs == nil {
		return nil, false
	}
	values := map[string]string{}
	for _, pair := range pairs {
		var name string
		var value *string
		if json.Unmarshal(pair["name"], &name) != nil || name == "" || json.Unmarshal(pair["value"], &value) != nil || value == nil {
			return nil, false
		}
		if headers {
			// Unicode case conversion can turn invalid tokens such as K into ASCII.
			key := strings.ToLower(name)
			if _, dup := values[key]; dup || !validHTTPHeader(name, *value) {
				return nil, false
			}
			name = key
		} else if strings.ContainsAny(name, "=\x00") || strings.ContainsRune(*value, 0) {
			return nil, false
		}
		values[name] = *value
	}
	return values, true
}

// EditorInventory is shared by a session and its delegated workers. Only the
// editor dispatcher replaces it. Each worker owns its own transport clients.
type EditorInventory struct {
	current atomic.Pointer[editorInventoryState]
}
type editorInventoryState struct {
	generation    uint64
	servers       []Server
	workspaceOnly bool
	entries       map[string]editorServerLifetime
}
type editorServerLifetime struct {
	key    inventoryKey
	ctx    context.Context
	cancel context.CancelFunc
}

func (i *EditorInventory) Replace(servers []Server, workspaceOnly bool, keys InventorySnapshot) {
	previous := i.current.Load()
	next := &editorInventoryState{servers: servers, workspaceOnly: workspaceOnly, entries: make(map[string]editorServerLifetime, len(keys))}
	retained := 0
	for name, key := range keys {
		if previous != nil {
			if old, ok := previous.entries[name]; ok && old.key == key {
				next.entries[name] = old
				retained++
				continue
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		next.entries[name] = editorServerLifetime{key, ctx, cancel}
	}
	if previous != nil {
		next.generation = previous.generation
		if retained != len(previous.entries) {
			next.generation++
		}
	}
	i.current.Store(next)
	if previous != nil {
		for name, old := range previous.entries {
			if entry, ok := next.entries[name]; !ok || entry.key != old.key {
				old.cancel()
			}
		}
	}
}
