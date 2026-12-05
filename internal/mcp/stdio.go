package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"gx/internal/subprocess"
)

const modernVersion = "2026-07-28"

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

type stdioClient struct {
	in     io.Writer
	lines  *bufio.Scanner
	id     int
	modern bool
}

func (c *stdioClient) send(value any) error { return json.NewEncoder(c.in).Encode(value) }
func (c *stdioClient) request(method string, params map[string]any) (int, error) {
	c.id++
	meta := map[string]any{"progressToken": c.id}
	if c.modern {
		meta["io.modelcontextprotocol/protocolVersion"] = modernVersion
		meta["io.modelcontextprotocol/clientCapabilities"] = map[string]any{}
		meta["io.modelcontextprotocol/clientInfo"] = clientInfo()
	}
	params["_meta"] = meta
	return c.id, c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params, "id": c.id})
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

func (c *stdioClient) call(method string, params map[string]any) (map[string]json.RawMessage, error) {
	id, err := c.request(method, params)
	if err != nil {
		return nil, err
	}
	for c.lines.Scan() {
		line := c.lines.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		msg, err := object(line)
		if err != nil {
			return nil, err
		}
		if string(msg["jsonrpc"]) != `"2.0"` {
			return nil, errors.New("invalid JSON-RPC version")
		}
		if m := msg["method"]; m != nil {
			if rid := msg["id"]; rid != nil {
				reply := map[string]any{"id": rid, "jsonrpc": "2.0"}
				if string(m) == `"ping"` {
					reply["result"] = map[string]any{}
				} else {
					reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
				}
				if err = c.send(reply); err != nil {
					return nil, err
				}
			}
			continue
		}
		if string(msg["id"]) != strconv.Itoa(id) {
			continue
		}
		if raw := msg["error"]; raw != nil {
			var e responseError
			if json.Unmarshal(raw, &e) != nil {
				return nil, errors.New("invalid JSON-RPC error")
			}
			return nil, &e
		}
		return object(msg["result"])
	}
	if err := c.lines.Err(); err != nil {
		return nil, err
	}
	return nil, io.ErrUnexpectedEOF
}

func (c *stdioClient) discover() (version string, tools bool, err error) {
	c.modern = true
	desc, err := c.call("server/discover", map[string]any{})
	var rpc *responseError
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
		_, err = c.request("subscriptions/listen", map[string]any{"notifications": map[string]bool{"toolsListChanged": true}})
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

func (c *stdioClient) list(s *Server) error {
	var cursor string
	totalBytes := 0
	seenCursors := map[string]bool{}
	names := map[string]bool{}
	var tools []Tool
	var omitted omissions
	for page := 0; page < 256; page++ {
		params := map[string]any{}
		if cursor != "" {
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
		var rows []json.RawMessage
		if json.Unmarshal(result["tools"], &rows) != nil || rows == nil {
			return errors.New(`"tools" is not a list`)
		}
		for _, raw := range rows {
			t, reason := parseTool(raw, names)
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
		if cursor == "" {
			s.Tools = append(s.Tools, tools...)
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
	*stdioClient
	close     func()
	interrupt func()
	version   string
}

func startStdio(parent context.Context, cwd string, s *Server) (*connection, error) {
	cmd := exec.CommandContext(parent, s.argv[0], s.argv[1:]...)
	subprocess.Configure(cmd)
	cmd.Dir = cwd
	if s.cwd != "" {
		cmd.Dir = s.cwd
		if !filepath.IsAbs(cmd.Dir) {
			cmd.Dir = filepath.Join(cwd, cmd.Dir)
		}
	}
	cmd.Env = []string{}
	for _, k := range []string{"HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER", "SystemRoot"} {
		if v, ok := os.LookupEnv(k); ok && !strings.HasPrefix(v, "()") {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	for k, v := range s.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	interrupt := func() { output.Close(); input.Close() }
	if err = cmd.Start(); err != nil {
		interrupt()
		return nil, err
	}
	closeConn := func() {
		input.Close()
		timer := time.AfterFunc(250*time.Millisecond, func() { cmd.Cancel() })
		cmd.Wait()
		timer.Stop()
		output.Close()
	}
	lines := bufio.NewScanner(output)
	lines.Buffer(make([]byte, 4096), 4<<20)
	c := &connection{stdioClient: &stdioClient{lines: lines, in: input}, close: closeConn, interrupt: interrupt}
	timeout := 30 * time.Second
	if s.timeout > 0 {
		timeout = time.Duration(min(s.timeout, int64(1<<63-1)/int64(time.Millisecond))) * time.Millisecond
	}
	err = c.withTimeout(parent, timeout, func() error {
		version, hasTools, err := c.discover()
		if err != nil {
			return err
		}
		c.version = version
		if hasTools {
			if err = c.list(s); err != nil {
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

// Only one exchange is in flight on this connection. On timeout, close both
// pipe ends so the exchange returns even if descendants hold the other ends.
func (c *connection) withTimeout(parent context.Context, timeout time.Duration, fn func() error) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { c.interrupt(); close(done) })
	err := fn()
	if !stop() {
		<-done
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func inspectStdio(ctx context.Context, cwd string, s *Server) (string, error) {
	c, err := startStdio(ctx, cwd, s)
	if err != nil {
		return "", err
	}
	defer c.close()
	return c.version, nil
}
