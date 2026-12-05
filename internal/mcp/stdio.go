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
	c := &connection{rpcClient: &rpcClient{pending: make(map[string]chan wireReply), in: input}, close: closeConn, interrupt: interrupt}
	go func() { defer close(readerDone); c.readStdio(lines) }()
	return c, nil
}

type wireReply struct {
	msg map[string]json.RawMessage
	err error
}

func (c *rpcClient) callStdio(req map[string]any, method string) (map[string]json.RawMessage, error) {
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
	reply := <-ch
	if reply.err != nil {
		if method == "tools/call" {
			return nil, fmt.Errorf("MCP connection ended before the reply. The tool may have run: %w", reply.err)
		}
		return nil, reply.err
	}
	return rpcResult(reply.msg)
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
				c.observe(msg)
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
