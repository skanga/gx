package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const modernVersion = "2026-07-28"

var errListChanged = errors.New("MCP tool list changed during discovery")
var errListUnreadable = errors.New("the answer is not a readable tool list")
var errDuplicate = errors.New("a field is written twice")

type Tool struct {
	schema      json.RawMessage
	Name        string `json:"name"`
	Description string `json:"description"`
}
type omissions struct {
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

type rpcClient struct {
	dead             atomic.Bool
	changed          func()
	nextID           atomic.Int64
	sentToolID       atomic.Int64
	http             *httpWire
	in               io.Writer
	writeMu          sync.Mutex
	pendingMu        sync.Mutex
	pending          map[string]chan wireReply
	readErr          error
	notices          subscription
	generation       atomic.Uint64
	firstListFailed  bool
	listedGeneration uint64
	expires          time.Time
	modern           bool
}

func (c *rpcClient) send(value map[string]any) error {
	if c.http != nil {
		_, err := c.http.exchange(value, c.modern)
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	err := encodeMessage(c.in, value)
	if err == nil && value["method"] == "tools/call" {
		c.sentToolID.Store(int64(value["id"].(int)))
	}
	return err
}

// Preserve raw JSON string tokens when echoing an opaque MCP requestState.
func encodeMessage(w io.Writer, message map[string]any) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(message)
}

func (c *rpcClient) request(method string, params map[string]any) map[string]any {
	id := int(c.nextID.Add(1))
	meta := map[string]any{"progressToken": id}
	if c.modern {
		meta["io.modelcontextprotocol/protocolVersion"] = modernVersion
		meta["io.modelcontextprotocol/clientCapabilities"] = map[string]any{}
		meta["io.modelcontextprotocol/clientInfo"] = clientInfo()
	}
	params["_meta"] = meta
	return map[string]any{"jsonrpc": "2.0", "method": method, "params": params, "id": id}
}
func clientInfo() map[string]string {
	version := "(devel)"
	if build, ok := debug.ReadBuildInfo(); ok && build.Main.Version != "" {
		version = build.Main.Version
	}
	return map[string]string{"name": "gx", "version": version}
}
func object(raw []byte) (map[string]json.RawMessage, error) {
	fields, err := members(raw)
	if err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(fields))
	for _, f := range fields {
		out[f.name] = f.raw
	}
	return out, nil
}

type responseError struct {
	Code int
	Data struct{ Supported []string }
}

func (e *responseError) Error() string {
	return fmt.Sprintf("server returned JSON-RPC error %d", e.Code)
}

func (c *rpcClient) call(method string, params map[string]any) (map[string]json.RawMessage, error) {
	req := c.request(method, params)
	if c.http != nil {
		msg, err := c.http.exchange(req, c.modern)
		if err != nil {
			return nil, err
		}
		return rpcResult(msg)
	}
	return c.callStdio(req, method)
}

func rpcResult(msg map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if raw := msg["error"]; raw != nil {
		var e responseError
		if json.Unmarshal(raw, &e) != nil {
			return nil, errors.New("invalid JSON-RPC error")
		}
		return nil, &e
	}
	return object(msg["result"])
}

func (c *rpcClient) discover() (version string, tools bool, err error) {
	c.modern = true
	desc, err := c.call("server/discover", map[string]any{})
	if errors.Is(err, errModernWithoutDiscovery) {
		return modernVersion, true, nil
	}
	var rpc *responseError
	if c.http != nil && errors.As(err, &rpc) && rpc.Code == -32022 && slices.Contains(rpc.Data.Supported, modernVersion) {
		desc, err = c.call("server/discover", map[string]any{})
		if errors.Is(err, errModernWithoutDiscovery) {
			return modernVersion, true, nil
		}
	}
	legacyVersions := []string{"2025-11-25", "2025-06-18", "2025-03-26"}
	var offered []string
	legacy := false
	if errors.As(err, &rpc) {
		switch rpc.Code {
		case -32601, -32602:
			legacy = true
		case -32022:
			offered = rpc.Data.Supported
		}
	} else if err == nil {
		if string(desc["resultType"]) != `"complete"` || json.Unmarshal(desc["supportedVersions"], &offered) != nil {
			return "", false, errors.New("invalid MCP discovery response")
		}
		if slices.Contains(offered, modernVersion) {
			version = modernVersion
			offered = nil
		}
	}
	requested := legacyVersions[0]
	for _, v := range legacyVersions {
		if slices.Contains(offered, v) {
			legacy = true
			requested = v
			break
		}
	}
	if legacy {
		c.modern = false
		desc, err = c.call("initialize", map[string]any{"protocolVersion": requested, "capabilities": map[string]any{}, "clientInfo": clientInfo()})
		if err != nil {
			return "", false, err
		}
		if json.Unmarshal(desc["protocolVersion"], &version) != nil || !slices.Contains(legacyVersions, version) {
			return "", false, errors.New("unsupported MCP version")
		}
		if c.http != nil {
			c.http.version = version
		}
		err = c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}})
	} else if err == nil && version == "" {
		return "", false, errors.New("unsupported MCP discovery response")
	}
	if err != nil {
		return "", false, err
	}
	caps, err := object(desc["capabilities"])
	if err != nil {
		return "", false, errors.New("invalid server capabilities")
	}
	if caps["tools"] == nil {
		return version, false, nil
	}
	if c.modern {
		req := c.request("subscriptions/listen", map[string]any{"notifications": map[string]bool{"toolsListChanged": true}})
		c.notices.start(req["id"].(int))
		if c.http == nil {
			err = c.send(req)
		} else {
			c.http.listen(req, c)
		}
	}
	return version, true, err
}

func parseTool(raw json.RawMessage, seen map[string]bool) (Tool, string) {
	fields, err := object(raw)
	if errors.Is(err, errDuplicate) {
		return Tool{}, errDuplicate.Error()
	}
	if err != nil {
		return Tool{}, "a definition can't be used"
	}
	var t Tool
	schema, err := object(fields["inputSchema"])
	if json.Unmarshal(fields["name"], &t.Name) != nil || t.Name == "" || err != nil {
		return Tool{}, "a name or schema is missing"
	}
	if bytes.ContainsRune(fields["name"], '\\') {
		return Tool{}, "a name is written with an escape"
	}
	if seen[t.Name] {
		return Tool{}, "a name is used by two tools"
	}
	if string(schema["type"]) != `"object"` {
		return Tool{}, "a definition can't be used"
	}
	if d := fields["description"]; d != nil && (string(d) == "null" || json.Unmarshal(d, &t.Description) != nil) {
		return Tool{}, "a definition can't be used"
	}
	first, _, _ := strings.Cut(t.Description, "\n")
	t.Description = strings.Trim(first, " \t\v\f\r")

	t.schema = fields["inputSchema"]
	seen[t.Name] = true
	return t, ""
}

func (c *rpcClient) list(s *Server) error {
	err := c.listPages(s)
	if errors.Is(err, errListChanged) {
		return c.listPages(s)
	}
	return err
}
func (c *rpcClient) listPages(s *Server) error {
	generation := c.generation.Load()
	var expires time.Time
	projections := map[string][]projection{}
	var cursor string
	totalBytes := 0
	seenCursors := map[string]bool{}
	names := map[string]bool{}
	var tools []Tool
	var omitted omissions
	for page := 0; page < 256; page++ {
		params := map[string]any{}
		if page > 0 {
			params["cursor"] = cursor
		}
		result, err := c.call("tools/list", params)
		if err != nil {
			var rpc *responseError
			if errors.As(err, &rpc) {
				return errors.New("the server answered the list with an error")
			}
			if errors.Is(err, errDuplicate) {
				return err
			}
			return errListUnreadable
		}
		if c.modern && string(result["resultType"]) != `"complete"` {
			return errors.New("the server's answer was not a finished list")
		}
		if c.modern {
			var ttl uint64
			_ = json.Unmarshal(result["ttlMs"], &ttl)
			due := time.Now().Add(time.Duration(min(ttl, uint64(86400000))) * time.Millisecond)
			if expires.IsZero() || due.Before(expires) {
				expires = due
			}
		}
		var rows []json.RawMessage
		if json.Unmarshal(result["tools"], &rows) != nil || rows == nil {
			return errors.New(`"tools" is not a list`)
		}
		for _, raw := range rows {
			t, reason := parseTool(raw, names)
			if reason == "" && c.http != nil && c.modern {
				projected, err := toolProjections(t.schema)
				if err != nil {
					reason = errProjection.Error()
					delete(names, t.Name)
				} else {
					projections[t.Name] = projected
				}
			}
			if reason != "" {
				if omitted.Count == 0 {
					omitted.Reason = reason
				} else if omitted.Reason != reason {
					omitted.Reason = "more than one reason"
				}
				omitted.Count++
				continue
			}
			totalBytes += len(t.Name) + len(t.Description) + len(t.schema)
			if len(tools) >= 4096 || totalBytes > 4<<20 {
				return errors.New("tool list exceeds catalog limit")
			}

			tools = append(tools, t)
		}
		cursor = ""
		if r := result["nextCursor"]; r != nil && json.Unmarshal(r, &cursor) != nil {
			return errListUnreadable
		}
		if result["nextCursor"] == nil || string(result["nextCursor"]) == "null" {
			if generation != c.generation.Load() {
				return errListChanged
			}
			c.firstListFailed = false
			c.expires = expires
			c.listedGeneration = generation
			if c.http != nil {
				c.http.projections = projections
			}
			s.Tools = tools
			s.ToolsLeftOut = nil
			if omitted.Count > 0 {
				s.ToolsLeftOut = &omitted
			}
			return nil
		}
		if seenCursors[cursor] {
			return errors.New("server repeated a tools/list cursor")
		}
		seenCursors[cursor] = true
	}
	return errors.New("tool list exceeds page limit")
}

type connection struct {
	attach  func() (string, bool, error)
	catalog Server
	*rpcClient
	close     func()
	interrupt func()
	version   string
}

func startupTimeout(s *Server) time.Duration {
	timeout := 30 * time.Second
	if s.timeout > 0 {
		timeout = time.Duration(min(s.timeout, int64(1<<63-1)/int64(time.Millisecond))) * time.Millisecond
	}
	return timeout
}

func startServer(parent context.Context, storage, cwd string, s *Server) (*connection, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	var c *connection
	var err error
	if s.Transport == "http" {
		c = openHTTP(context.WithoutCancel(parent), s)
	} else {
		if s.shared {
			c, err = openShared(parent, storage, cwd, s)
		}
		// Private stdio also supports platforms that cannot bind an owner socket.
		if c == nil && err == nil {
			c, err = openStdio(context.WithoutCancel(parent), cwd, s)
		}
	}
	if err != nil {
		return nil, err
	}
	err = c.withTimeout(parent, startupTimeout(s), func() error {
		var version string
		var hasTools bool
		var err error
		if c.attach != nil {
			version, hasTools, err = c.attach()
		} else {
			version, hasTools, err = c.discover()
		}
		if err != nil {
			return err
		}
		c.version = version
		if hasTools {
			if err = c.list(s); err != nil {
				c.firstListFailed = true
				msg := err.Error()
				s.ToolsError = &msg
			}
		}
		return nil
	})
	if err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// Interrupt the active transport on timeout and wait for its callback to finish.
func (c *connection) withTimeout(parent context.Context, timeout time.Duration, fn func() error) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	return c.withContext(ctx, fn)
}

func (c *connection) withContext(ctx context.Context, fn func() error) error {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		c.dead.Store(true)
		if id := c.sentToolID.Load(); id > 0 && c.attach == nil {
			if c.http == nil {
				c.cancelStdio(int(id))
			} else if !c.modern {
				c.http.cancelCall(int(id))
			}
		}
		c.interrupt()
		close(done)
	})
	err := fn()
	if !stop() {
		<-done
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
