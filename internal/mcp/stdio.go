package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	readCtx, stopReader := context.WithCancel(parent)
	readerDone := make(chan struct{})
	closeConn := func() {
		stopReader()
		defer func() { <-readerDone }()
		input.Close()
		timer := time.AfterFunc(250*time.Millisecond, func() { cmd.Cancel() })
		cmd.Wait()
		timer.Stop()
		output.Close()
	}
	lines := bufio.NewScanner(output)
	lines.Buffer(make([]byte, 4096), 4<<20)
	c := &connection{rpcClient: &rpcClient{replies: make(chan wireReply), in: input}, close: closeConn, interrupt: interrupt}
	go func() { defer close(readerDone); c.readStdio(readCtx, lines) }()
	return c, nil
}

type wireReply struct {
	msg map[string]json.RawMessage
	err error
}

// Read notifications even while the user is considering an approval.
func (c *rpcClient) readStdio(ctx context.Context, lines *bufio.Scanner) {
	defer close(c.replies)
	defer c.dead.Store(true)
	deliver := func(reply wireReply) bool {
		select {
		case c.replies <- reply:
			return true
		case <-ctx.Done():
			return false
		}
	}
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
			deliver(wireReply{err: err})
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
					deliver(wireReply{err: err})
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
		if expected := c.expected.Load(); expected == 0 || string(msg["id"]) != strconv.FormatInt(expected, 10) {
			continue
		}
		if !deliver(wireReply{msg: msg}) {
			return
		}
	}
	if err := lines.Err(); err != nil {
		deliver(wireReply{err: err})
	}
}
