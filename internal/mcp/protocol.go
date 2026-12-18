package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const modernVersion = "2026-07-28"

var errInvalidCursor = errors.New("the server answered the list with an error")
var errListUnanswered = errors.New("the server did not answer the tool list")
var errListUnreadable = errors.New("the answer is not a readable tool list")
var errDuplicate = errors.New("a field is written twice")

type Tool struct {
	projections     []projection
	fullDescription string
	title, alias    string
	displayTitle    string
	schema          json.RawMessage
	Name            string `json:"name"`
	Description     string `json:"description"`
}
type omissions struct {
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

type rpcClient struct {
	startup                  *startupOutput
	progress                 sync.Map // wire request ID -> *progressWatch
	instructions             *string
	forms                    bool
	editorInput              EditorInputMode
	version                  string
	direct                   directSlot
	completions              urlCompletions
	editorURLs               legacyEditorURLs
	sharedPeer               bool
	ownerURLCompletions      bool
	ownerEditorURLs          bool
	ownerRequiredURLs        bool
	ownerRequestCancellation bool
	dead                     atomic.Bool
	changed                  func()
	nextID                   atomic.Int64
	sentToolID               atomic.Int64
	http                     *httpWire
	in                       io.WriteCloser
	writeSlot                chan struct{}
	writeDeadline            func(time.Time) error
	pendingMu                sync.Mutex
	pending                  map[string]*pendingRequest
	refusedGrace             time.Duration
	readErr                  error
	notices                  subscription
	generation               atomic.Uint64
	initialListError         error
	listedGeneration         uint64
	expires                  time.Time
	modern                   bool
}

func (c *rpcClient) send(value map[string]any) error {
	if c.http != nil {
		_, err := c.http.exchange(value, c.modern)
		return err
	}
	c.writeSlot <- struct{}{}
	defer func() { <-c.writeSlot }()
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
		caps := map[string]any{}
		if c.forms {
			caps["elicitation"] = c.editorInput.capabilities()
		}
		meta["io.modelcontextprotocol/clientCapabilities"] = caps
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
	Code    int64
	Message string
	Data    json.RawMessage
}

func (e *responseError) supportedVersions() []string {
	var info struct{ Supported []string }
	_ = json.Unmarshal(e.Data, &info)
	return info.Supported
}

func (e *responseError) urlForms() ([]Form, error) {
	var info struct{ Elicitations json.RawMessage }
	if json.Unmarshal(e.Data, &info) != nil {
		return nil, malformedRound
	}
	return requiredURLForms(info.Elicitations)
}

func (e *responseError) Error() string {
	return fmt.Sprintf("server returned JSON-RPC error %d", e.Code)
}

func (c *rpcClient) call(method string, params map[string]any) (map[string]json.RawMessage, error) {
	return c.callRequest(c.request(method, params), method)
}
func (c *rpcClient) callRequest(req map[string]any, method string) (map[string]json.RawMessage, error) {
	if c.http != nil {
		var msg map[string]json.RawMessage
		var err error
		if !c.modern && c.version != "" && (method == "tools/call" || method == "tools/list") {
			msg, err = c.legacyExchange(req, method)
		} else {
			msg, err = c.http.exchange(req, c.modern)
		}
		if err != nil {
			return nil, err
		}
		if !c.modern && method == "tools/call" {
			c.completions.observe(msg)
		}
		return rpcResult(msg)
	}
	return c.callStdio(req, method)
}

func rpcResult(msg map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if raw := msg["error"]; raw != nil {
		var fields struct {
			Code    *int64
			Message *string
			Data    json.RawMessage
		}
		if json.Unmarshal(raw, &fields) != nil || fields.Code == nil || fields.Message == nil {
			return nil, errors.New("invalid JSON-RPC error")
		}
		return nil, &responseError{Code: *fields.Code, Message: *fields.Message, Data: fields.Data}
	}
	return object(msg["result"])
}

// The runtime serializes catalog and tool operations on this connection.
func (c *rpcClient) legacyExchange(req map[string]any, method string) (map[string]json.RawMessage, error) {
	w := c.http
	if !w.expired.Load() {
		msg, err := w.exchange(req, false)
		if err != errSessionRejected {
			return msg, err
		}
	}
	w.stopLegacyListener()
	c.editorURLs.reset()
	w.sessionMu.Lock()
	w.session, w.version = "", ""
	w.sessionMu.Unlock()
	w.expired.Store(false)
	c.generation.Add(1)
	desc, err := c.initializeLegacy(c.version)
	if err != nil {
		c.dead.Store(true)
		return nil, err
	}
	caps, err := object(desc["capabilities"])
	if err != nil || caps["tools"] == nil {
		c.dead.Store(true)
		return nil, errors.New("renewed MCP session did not advertise tools")
	}
	w.listenLegacy(c)
	if method == "tools/list" && req["params"].(map[string]any)["cursor"] != nil {
		return nil, errInvalidCursor
	}
	// Reuse the original JSON-RPC ID and arguments exactly once.
	return w.exchange(req, false)
}

var errDiscoveryTimeout = errors.New("MCP discovery probe timed out")

var legacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

func (c *rpcClient) discover() (version string, tools bool, err error) {
	c.modern = true
	desc, err := c.call("server/discover", map[string]any{})
	if errors.Is(err, errModernWithoutDiscovery) {
		return modernVersion, true, nil
	}
	var rpc *responseError
	// Once a modern server has answered, only fall back to versions
	// it explicitly offered, even if a subsequent probe is inconclusive.
	var previous []string
	if c.http != nil && errors.As(err, &rpc) && rpc.Code == -32022 && slices.Contains(rpc.supportedVersions(), modernVersion) {
		previous = rpc.supportedVersions()
		desc, err = c.call("server/discover", map[string]any{})
		if errors.Is(err, errModernWithoutDiscovery) {
			return modernVersion, true, nil
		}
	}
	var offered []string
	legacy := false
	switch {
	case errors.Is(err, errDiscoveryTimeout):
		legacy = true
	case errors.As(err, &rpc):
		switch rpc.Code {
		case -32020, -32021: // Header mismatch or missing client capability.
			return "", false, err
		case -32022:
			offered = rpc.supportedVersions()
		default:
			legacy = true
		}
	case err != nil:
		return "", false, err
	default:
		// Older servers sometimes answer unknown methods with an empty
		// result. Only a complete discovery result establishes a version list.
		var resultType string
		if json.Unmarshal(desc["resultType"], &resultType) != nil || resultType != "complete" || json.Unmarshal(desc["supportedVersions"], &offered) != nil || offered == nil {
			legacy = true
			offered = nil
		} else if slices.Contains(offered, modernVersion) {
			version = modernVersion
		}
	}
	if legacy && previous != nil {
		offered = previous
		legacy = false
	}
	if version == "" && !legacy {
		legacy = slices.ContainsFunc(legacyVersions, func(v string) bool { return slices.Contains(offered, v) })
		if !legacy {
			return "", false, errors.New("it supports no MCP version gx speaks")
		}
	}
	if legacy {
		c.modern = false
		desc, err = c.initializeLegacy(legacyVersions[0])
		version = c.version
	}
	if err != nil {
		return "", false, err
	}
	caps, err := object(desc["capabilities"])
	if err != nil {
		return "", false, errors.New("invalid server capabilities")
	}
	if !legacy {
		c.keepInstructions(desc)
	}
	if legacy && c.http != nil {
		c.http.listenLegacy(c)
	}
	if caps["tools"] == nil {
		return version, false, nil
	}
	if c.modern {
		req := c.listenRequest()
		if c.http == nil {
			err = c.send(req)
		} else {
			c.http.listen(req, c)
		}
	}
	return version, true, err
}

func (c *rpcClient) initializeLegacy(requested string) (map[string]json.RawMessage, error) {
	caps := map[string]any{}
	if c.forms && supportsDirect(requested) && (requested == "2025-11-25" || c.editorInput.allows(EditorForm)) {
		modes := map[string]any{}
		if requested == "2025-11-25" {
			modes = c.editorInput.capabilities()
		}
		caps["elicitation"] = modes
	}
	desc, err := c.call("initialize", map[string]any{"protocolVersion": requested, "capabilities": caps, "clientInfo": clientInfo()})
	if err != nil {
		return nil, err
	}
	var version string
	if json.Unmarshal(desc["protocolVersion"], &version) != nil || !slices.Contains(legacyVersions, version) {
		return nil, errors.New("unsupported MCP version")
	}
	c.keepInstructions(desc)
	c.version = version
	if c.http != nil {
		c.http.sessionMu.Lock()
		c.http.version = version
		c.http.sessionMu.Unlock()
	}
	err = c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}})
	return desc, err
}

func (c *rpcClient) list(s *Server) error {
	err := c.listPages(s)
	if err == errInvalidCursor {
		// Discard the unfinished pages and ask for a new first page.
		err = c.listPages(s)
	}
	if err == malformedRound {
		err = errListUnreadable
	}
	if err == errInvalidCursor || err == errListUnreadable || err == errDuplicate {
		return catalogRefusal{reason: err.Error()}
	}
	return err
}
func (c *rpcClient) listPages(s *Server) error {
	generation := c.generation.Load()
	var expires time.Time
	var cursor json.RawMessage
	var totalBytes uint64
	names := map[string]bool{}
	var tools []Tool
	var omitted omissions
	const maxPages = 100
	for page := 1; ; page++ {
		params := map[string]any{}
		if cursor != nil {
			params["cursor"] = cursor
		}
		result, err := c.call("tools/list", params)
		if err != nil {
			var rpc *responseError
			if errors.As(err, &rpc) {
				if rpc.Code == -32602 && cursor != nil {
					return errInvalidCursor
				}
				return catalogRefusal{reason: "the server answered the list with an error"}
			}
			return err
		}
		if raw := result["resultType"]; raw != nil {
			var kind string
			if json.Unmarshal(raw, &kind) != nil || kind != "complete" {
				return catalogRefusal{reason: "the server's answer was not a finished list"}
			}
		}
		if c.modern {
			var ttl uint64
			_ = json.Unmarshal(result["ttlMs"], &ttl)
			due := time.Now().Add(time.Duration(min(ttl, uint64(86400000))) * time.Millisecond)
			if expires.IsZero() || due.Before(expires) {
				expires = due
			}
		}
		if result["tools"] == nil {
			return errListUnreadable
		}
		var rows []json.RawMessage
		if json.Unmarshal(result["tools"], &rows) != nil || rows == nil {
			return catalogRefusal{reason: `"tools" is not a list`}
		}
		for _, raw := range rows {
			t, reason := parseTool(raw, names)
			if reason == "" && c.modern {
				projected, err := toolProjections(t.schema)
				if err != nil {
					reason = err.Error()
					delete(names, t.Name)
				} else if c.http != nil {
					t.projections = projected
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
			totalBytes += uint64(len(raw))
			if totalBytes > 1<<32-1 {
				return errors.New("tool list exceeds catalog limit")
			}

			tools = append(tools, t)
		}
		cursor = result["nextCursor"]
		if string(cursor) == "null" {
			cursor = nil
		}
		if cursor != nil && cursor[0] != '"' {
			return errListUnreadable
		}
		if cursor == nil || page == maxPages {
			c.initialListError = nil
			s.ToolsError = nil
			s.toolsUnavailable = 0
			c.expires = expires
			// A change received during discovery makes this snapshot stale
			// on the next use, even if its TTL has not expired.
			c.listedGeneration = generation
			s.Tools = tools
			s.ToolsLeftOut = nil
			if omitted.Count > 0 {
				s.ToolsLeftOut = &omitted
			}
			return nil
		}
	}
}

type connection struct {
	editorLifetime context.Context
	borrowers      int
	retired        bool
	attach         func() (string, bool, error)
	catalog        Server
	*rpcClient
	close     func()
	interrupt func()
}

func startupTimeout(s *Server) time.Duration {
	timeout := 30 * time.Second
	if s.timeout > 0 {
		timeout = time.Duration(min(s.timeout, int64(1<<63-1)/int64(time.Millisecond))) * time.Millisecond
	}
	return timeout
}

// Keep the deadline identifiable by doctor while reporting the failed
// handshake to the user.
type initializeTimeout struct{}

func (initializeTimeout) Error() string {
	return "it refused or never answered gx's initialize request"
}
func (initializeTimeout) Unwrap() error { return context.DeadlineExceeded }

func startServer(parent context.Context, storage, cwd string, s *Server, forms bool, modes EditorInputMode) (*connection, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	var c *connection
	var err error
	if s.Transport == "http" {
		c = openHTTP(context.WithoutCancel(parent), s)
		c.http.storage, c.http.cwd = storage, cwd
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
	c.forms, c.editorInput = forms, modes
	timeout := startupTimeout(s)
	// Give the owner time to reap the child and send the startup result.
	if c.attach != nil {
		timeout += time.Second
	}
	err = c.withTimeout(parent, timeout, func() error {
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
		if c.startup != nil {
			c.startup.finish(nil, nil)
		}
		if hasTools {
			if err = c.list(s); err != nil {
				c.initialListError = err
				s.recordListRefusal(err)
			}
		}
		return nil
	})
	if err != nil {
		if s.Transport == "stdio" && c.version == "" && c.attach == nil && parent.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || err.Error() == context.DeadlineExceeded.Error()) {
			err = initializeTimeout{}
		}
		c.close()
		if c.startup != nil && c.version == "" && parent.Err() == nil {
			err = c.startup.finish(err, s.env)
		}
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
