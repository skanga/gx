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
	"strconv"
	"strings"
	"time"

	"gx/internal/subprocess"
)

func openStdio(parent context.Context, cwd string, s *Server) (*connection, error) {
	launch := stdioLaunch(cwd, s)
	return launch.open(parent, nil)
}

type launchSpec struct {
	Path string
	Args []string
	Dir  string
	Env  map[string]string
}

func stdioLaunch(cwd string, s *Server) launchSpec {
	launch := launchSpec{Args: s.argv, Dir: cwd, Env: map[string]string{}}
	path, err := exec.LookPath(s.argv[0])
	if strings.ContainsAny(s.argv[0], string(os.PathSeparator)) {
		launch.Path = s.argv[0]
	} else if err == nil {
		launch.Path = path
	}
	if s.cwd != "" {
		launch.Dir = s.cwd
		if !filepath.IsAbs(launch.Dir) {
			launch.Dir = filepath.Join(cwd, launch.Dir)
		}
	}
	for _, k := range []string{"HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER", "SystemRoot"} {
		if v, ok := os.LookupEnv(k); ok && !strings.HasPrefix(v, "()") {
			launch.Env[k] = v
		}
	}
	for k, v := range s.env {
		launch.Env[k] = v
	}
	return launch
}

func (launch launchSpec) open(parent context.Context, changed func()) (*connection, error) {
	if launch.Path == "" {
		return nil, fmt.Errorf("MCP executable %q was not found", launch.Args[0])
	}
	cmd := exec.CommandContext(parent, launch.Path, launch.Args[1:]...)
	cmd.Args[0] = launch.Args[0]
	subprocess.Configure(cmd)
	cmd.Dir = launch.Dir
	cmd.Env = []string{}
	for k, v := range launch.Env {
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
	readerDone := make(chan struct{})
	closeConn := func() {
		defer func() { <-readerDone }()
		input.Close()
		timer := time.AfterFunc(250*time.Millisecond, func() { cmd.Cancel() })
		cmd.Wait()
		timer.Stop()
		output.Close()
	}
	lines := bufio.NewScanner(output)
	lines.Buffer(make([]byte, 4096), 4<<20)
	c := &connection{rpcClient: &rpcClient{pending: make(map[string]chan wireReply), in: input, changed: changed}, close: closeConn, interrupt: interrupt}
	go func() { defer close(readerDone); c.readStdio(lines) }()
	return c, nil
}

type lostToolCall struct{ cause error }

func (e *lostToolCall) Error() string { return "The tool may have run." }
func (e *lostToolCall) Unwrap() error { return e.cause }

type wireReply struct {
	msg map[string]json.RawMessage
	err error
}

func (c *rpcClient) callStdio(req map[string]any, method string) (map[string]json.RawMessage, error) {
	msg, err := c.exchangeStdio(req, method, nil)
	if err != nil {
		return nil, err
	}
	return rpcResult(msg)
}

func (c *rpcClient) exchangeStdio(req map[string]any, method string, done <-chan struct{}) (map[string]json.RawMessage, error) {
	id := strconv.Itoa(req["id"].(int))
	ch := make(chan wireReply, 1)
	c.pendingMu.Lock()
	if c.readErr != nil {
		err := c.readErr
		c.pendingMu.Unlock()
		return nil, err
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()
	if err := c.send(req); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, err
	}
	if method == "tools/call" {
		defer c.sentToolID.CompareAndSwap(int64(req["id"].(int)), 0)
	}
	var reply wireReply
	select {
	case reply = <-ch:
	case <-done:
		if method == "tools/call" {
			// The shared owner's upstream ID belongs to this peer's call.
			c.cancelStdio(req["id"].(int))
		}
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, context.Canceled
	}
	if reply.err != nil {
		if method == "tools/call" {
			return nil, &lostToolCall{cause: reply.err}
		}
		return nil, reply.err
	}
	return reply.msg, nil
}

func cancelMessage(id int) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]int{"requestId": id}}
}

// Cancellation must not wait behind a blocked pipe write or keep a dead
// server alive. Closing the transport remains the fallback.
func (c *rpcClient) cancelStdio(id int) {
	w, ok := c.in.(interface{ SetWriteDeadline(time.Time) error })
	if !ok || !c.writeMu.TryLock() {
		return
	}
	defer c.writeMu.Unlock()
	if w.SetWriteDeadline(time.Now().Add(200*time.Millisecond)) != nil {
		return
	}
	defer w.SetWriteDeadline(time.Time{})
	_ = encodeMessage(c.in, cancelMessage(id))
}

// Read notifications even while the user is considering an approval.
func (c *rpcClient) readStdio(lines *bufio.Scanner) {
	var terminalErr error
	defer func() {
		c.pendingMu.Lock()
		defer c.pendingMu.Unlock()
		c.dead.Store(true)
		c.readErr = terminalErr
		for id, ch := range c.pending {
			ch <- wireReply{err: terminalErr}
			delete(c.pending, id)
		}
	}()
	for lines.Scan() {
		line := lines.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		msg, err := object(line)
		if err == nil && string(msg["jsonrpc"]) != `"2.0"` {
			err = errors.New("invalid JSON-RPC version")
		}
		if err != nil {
			terminalErr = err
			return
		}
		if method := msg["method"]; method != nil {
			if id := msg["id"]; id != nil {
				if string(method) == `"elicitation/create"` && c.direct.dispatch(c, id, msg["params"]) {
					continue
				}
				reply := map[string]any{"id": id, "jsonrpc": "2.0"}
				if string(method) == `"ping"` {
					reply["result"] = map[string]any{}
				} else {
					reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
				}
				if err := c.send(reply); err != nil {
					terminalErr = err
					return
				}
			} else {
				if string(method) == `"notifications/cancelled"` {
					p, _ := object(msg["params"])
					c.direct.cancelRequest(p["requestId"])
				}
				before := c.generation.Load()
				c.observe(msg)
				if c.changed != nil && c.generation.Load() != before {
					c.changed()
				}
			}
			continue
		}
		if c.observe(msg) {
			continue
		}
		id := string(msg["id"])
		c.pendingMu.Lock()
		if ch := c.pending[id]; ch != nil {
			delete(c.pending, id)
			ch <- wireReply{msg: msg}
		}
		c.pendingMu.Unlock()
	}
	terminalErr = lines.Err()
	if terminalErr == nil {
		terminalErr = io.ErrUnexpectedEOF
	}
}
