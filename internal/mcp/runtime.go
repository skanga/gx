package mcp

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

// Runtime owns the lazily started servers for one sequential agent turn.
type Runtime struct {
	ctx          context.Context
	storage, cwd string
	servers      []Server
	connections  map[string]*connection
	aliases      map[string]Match
	reserved     map[string]toolIdentity
	failures     map[string]error
}

type toolIdentity struct{ server, name string }

type Match struct {
	Name        string          `json:"name"`
	Server      string          `json:"server"`
	Description string          `json:"description"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	wireName    string
}

func NewRuntime(ctx context.Context, storage, cwd string) (*Runtime, []string, error) {
	servers, notes, err := Inventory(storage, cwd)
	if err != nil || len(servers) == 0 {
		return nil, notes, err
	}
	return &Runtime{ctx: ctx, storage: storage, cwd: cwd, servers: servers, connections: map[string]*connection{}, aliases: map[string]Match{}, reserved: map[string]toolIdentity{}, failures: map[string]error{}}, notes, nil
}
func (r *Runtime) Close() {
	if r != nil {
		for _, c := range r.connections {
			c.close()
		}
	}
}
func (r *Runtime) Menu() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nMCP servers (use toolbox open, or search with server):\n")
	for _, s := range r.servers {
		fmt.Fprintf(&b, "- %s (%s)\n", s.Name, s.Status)
	}
	return b.String()
}
func (r *Runtime) server(name string) *Server {
	if r != nil {
		for i := range r.servers {
			if r.servers[i].Name == name {
				return &r.servers[i]
			}
		}
	}
	return nil
}
func (r *Runtime) HasServer(name string) bool { return r.server(name) != nil }
func prefix(s string) string {
	p := "mcp_" + s + "_"
	return p[:min(len(p), 64)]
}
func (r *Runtime) owner(alias string) (*Server, error) {
	if r != nil {
		if id, ok := r.reserved[alias]; ok {
			return r.server(id.server), nil
		}
	}
	var owner *Server
	if r != nil {
		for i := range r.servers {
			if strings.HasPrefix(alias, prefix(r.servers[i].Name)) {
				if owner != nil {
					return nil, errors.New("ambiguous MCP alias; search the intended server first")
				}
				owner = &r.servers[i]
			}
		}
	}
	if owner == nil {
		return nil, fmt.Errorf("unknown MCP tool %q", alias)
	}
	return owner, nil
}

// Use the configured server identity in both the approval target and a remembered grant.
func (r *Runtime) Target(alias string) (string, error) {
	s, err := r.owner(alias)
	if err != nil {
		return "", err
	}
	target := fmt.Sprintf("MCP server %s · %s · %x", s.Name, s.File, s.identity[:8])
	if m, ok := r.aliases[alias]; ok {
		target += fmt.Sprintf(" · tool %q", m.wireName)
	}
	return target, nil
}

func (r *Runtime) KnownTool(alias string) bool {
	_, ok := r.aliases[alias]
	return ok
}

func (r *Runtime) load(s *Server) error {
	if s.Status != "not_started" || (s.Transport != "stdio" && s.Transport != "http") {
		return fmt.Errorf("MCP server %q is unavailable (%s, %s)", s.Name, s.Transport, s.Status)
	}
	// Recheck workspace approval and launch configuration before each access.
	current, _, err := Inventory(r.storage, r.cwd)
	if err != nil {
		return err
	}
	valid := false
	for _, v := range current {
		if v.Name == s.Name && v.Status == s.Status && v.Source == s.Source && v.identity == s.identity && reflect.DeepEqual(v.argv, s.argv) && reflect.DeepEqual(v.env, s.env) && v.cwd == s.cwd && v.endpoint == s.endpoint && reflect.DeepEqual(v.headers, s.headers) {
			valid = true
			break
		}
	}
	if !valid {
		return fmt.Errorf("MCP server %q changed; start a new turn", s.Name)
	}
	if err := r.failures[s.Name]; err != nil {
		return err
	}
	copy := *s
	c := r.connections[s.Name]
	if c != nil {
		expired := !c.expires.IsZero() && !time.Now().Before(c.expires)
		if !c.firstListFailed && !expired && c.listedGeneration == c.generation.Load() {
			return nil
		}
		err := c.withTimeout(r.ctx, startupTimeout(s), func() error { return c.list(&copy) })
		if err != nil {
			// Keep the complete last good catalog. Retry on the next operation.
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			if c.firstListFailed || errors.Is(err, errListChanged) {
				return err
			}
			if errors.Is(err, context.DeadlineExceeded) {
				r.failures[s.Name] = err
				return err
			}
			return nil
		}
	} else {
		c, err = startServer(r.ctx, r.cwd, &copy)
		if err != nil {
			r.failures[s.Name] = err
			return err
		}
		r.connections[s.Name] = c
	}
	if copy.ToolsError != nil {
		return errors.New(*copy.ToolsError)
	}
	for alias, m := range r.aliases {
		if m.Server == s.Name {
			delete(r.aliases, alias)
		}
	}
	for _, t := range copy.Tools {
		buf := []byte("mcp_" + s.Name + "_" + t.Name)
		for i, b := range buf {
			if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-') {
				buf[i] = '_'
			}
		}
		base := string(buf[:min(64, len(buf))])
		alias := base
		identity := toolIdentity{s.Name, t.Name}
		for n := 2; r.reserved[alias] != (toolIdentity{}) && r.reserved[alias] != identity; n++ {
			suffix := fmt.Sprintf("_%d", n)
			alias = base[:min(len(base), 64-len(suffix))] + suffix
		}
		r.reserved[alias] = identity
		r.aliases[alias] = Match{Name: alias, Server: s.Name, Description: t.Description, Arguments: t.schema, wireName: t.Name}
	}
	return nil
}

func (r *Runtime) find(alias string) (Match, error) {
	s, err := r.owner(alias)
	if err != nil {
		return Match{}, err
	}
	if err = r.load(s); err != nil {
		return Match{}, err
	}
	m, ok := r.aliases[alias]
	if !ok {
		if _, wasKnown := r.reserved[alias]; wasKnown {
			return Match{}, fmt.Errorf("%s is no longer available. Use toolbox search to find current tools.", alias)
		}
		return Match{}, fmt.Errorf("no tool named %q on MCP server %s", alias, s.Name)
	}
	return m, nil
}

func (r *Runtime) Open(name string) (string, error) {
	var result any
	if s := r.server(name); s != nil {
		if err := r.load(s); err != nil {
			return "", err
		}
		tools := []Match{}
		for _, m := range r.aliases {
			if m.Server == name {
				tools = append(tools, m)
			}
		}
		sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
		page, err := json.Marshal(map[string]any{"tools": tools, "count": len(tools), "total_matches": len(tools)})
		if err != nil {
			return "", err
		}
		if len(tools) > 0 && len(tools) <= 10 && len(page) <= 8192 {
			return fmt.Sprintf("Tools of MCP server %s, each with its arguments:\n%s\nRun one with toolbox run: its name and arguments matching its schema.", name, page), nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Tools of MCP server %s, one per line with what it does:\n", name)
		for _, m := range tools {
			fmt.Fprintf(&b, "%s: %s\n", m.Name, m.Description)
		}
		fmt.Fprintf(&b, "Search this server with toolbox search and server %q for tool arguments.", name)
		return b.String(), nil
	} else {
		m, err := r.find(name)
		if err != nil {
			return "", err
		}
		result = m
	}
	data, err := json.Marshal(result)
	return string(data), err
}

func (r *Runtime) Search(query, server string) ([]Match, []string, error) {
	if server != "" && !r.HasServer(server) {
		return nil, nil, fmt.Errorf("unknown MCP server %q", server)
	}
	words := strings.FieldsFunc(strings.ToLower(query), func(c rune) bool { return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') })
	type hit struct {
		m     Match
		score int
	}
	var hits []hit
	var unavailable []string
	for i := range r.servers {
		s := &r.servers[i]
		if server != "" && server != s.Name {
			continue
		}
		if err := r.load(s); err != nil {
			if r.ctx.Err() != nil {
				return nil, nil, r.ctx.Err()
			}
			if server != "" {
				return nil, nil, err
			}
			unavailable = append(unavailable, s.Name)
			continue
		}
		for _, m := range r.aliases {
			if m.Server != s.Name {
				continue
			}
			score := 0
			for _, term := range words {
				if strings.Contains(strings.ToLower(m.Name), term) {
					score += 3
				} else if strings.Contains(strings.ToLower(m.Description), term) {
					score++
				}
			}
			if strings.EqualFold(query, m.Name) || strings.EqualFold(query, m.wireName) {
				score += 100
			}
			if query == "" || score > 0 {
				hits = append(hits, hit{m, score})
			}
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].m.Name < hits[j].m.Name
	})
	matches := make([]Match, len(hits))
	for i, h := range hits {
		matches[i] = h.m
	}
	return matches, unavailable, nil
}

func (r *Runtime) Run(ctx context.Context, alias, args string) (string, error) {
	if _, err := object([]byte(args)); err != nil {
		return "", errors.New("MCP tool arguments must be an object with unique fields")
	}
	m, err := r.find(alias)
	if err != nil {
		return "", err
	}
	c := r.connections[m.Server]
	var result map[string]json.RawMessage
	timeout := 5 * time.Minute
	if ms := r.server(m.Server).operationTimeout; ms > 0 {
		timeout = time.Duration(min(ms, int64(1<<63-1)/int64(time.Millisecond))) * time.Millisecond
	}
	err = c.withTimeout(ctx, timeout, func() error {
		var e error
		result, e = c.call("tools/call", map[string]any{"name": m.wireName, "arguments": json.RawMessage(args)})
		return e
	})
	if err != nil {
		var rpc *responseError
		if !errors.As(err, &rpc) {
			r.failures[m.Server] = err
		}
		return "", err
	}
	if c.modern && string(result["resultType"]) != `"complete"` {
		return "", errors.New("MCP tool did not return a complete result")
	}
	if result["content"] == nil && result["structuredContent"] == nil {
		return "", errors.New("MCP tool returned no content")
	}
	delete(result, "resultType")
	out, err := json.Marshal(map[string]any{"server": m.Server, "tool": m.Name, "result": result})
	if err != nil {
		return "", err
	}
	if string(result["isError"]) == "true" {
		return string(out), errors.New("MCP tool reported an error")
	}
	return string(out), nil
}
