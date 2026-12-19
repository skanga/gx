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
	"sync"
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
	startup := new(startupOutput)
	cmd.Stderr = startup
	cmd.WaitDelay = 250 * time.Millisecond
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
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			startup.exitCode = &code
		}
		output.Close()
	}
	lines := messageScanner(output, maxMessageBytes)
	client := newStdioClient(input)
	client.changed = changed
	client.startup = startup
	c := &connection{rpcClient: client, close: sync.OnceFunc(closeConn), interrupt: interrupt}
	go func() {
		defer close(readerDone)
		c.readStdio(lines)
		if errors.Is(lines.Err(), errMessageTooLarge) {
			cmd.Cancel()
		}
	}()
	return c, nil
}

func newStdioClient(input io.WriteCloser) *rpcClient {
	c := &rpcClient{in: input, writeSlot: make(chan struct{}, 1), pending: make(map[string]*pendingRequest), refusedGrace: 30 * time.Second}
	if w, ok := input.(interface{ SetWriteDeadline(time.Time) error }); ok && w.SetWriteDeadline(time.Time{}) == nil {
		c.writeDeadline = w.SetWriteDeadline
	}
	return c
}

const maxMessageBytes = 16 << 20

var errMessageTooLarge = errors.New("reply was larger than 16 MiB")

// Allow space for CRLF after a full-size frame. Detect overflow explicitly
// so a discarded reply is distinguishable from a server crash.
func messageScanner(r io.Reader, limit int) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), limit+2)
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		advance, line, err := bufio.ScanLines(data, atEOF)
		if len(line) > limit || line == nil && len(data) > limit && !(len(data) == limit+1 && data[limit] == '\r') {
			return 0, nil, errMessageTooLarge
		}
		return advance, line, err
	})
	return scanner
}

type lostToolCall struct{ cause error }

func (e *lostToolCall) Error() string { return "The tool may have run." }
func (e *lostToolCall) Unwrap() error { return e.cause }

type wireReply struct {
	listErr error // Local decoder diagnostic for a tools/list request.
	cancel  bool
	msg     map[string]json.RawMessage
	err     error
}

func (c *rpcClient) callStdio(req map[string]any, method string) (map[string]json.RawMessage, error) {
	ctx := context.Background()
	if method == "server/discover" {
		// Some older servers ignore unknown methods. Leave the transport open
		// for initialize while retiring the unanswered discovery request ID.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	msg, err := c.exchangeStdio(req, method, ctx)
	if method == "server/discover" && errors.Is(err, context.DeadlineExceeded) {
		return nil, errDiscoveryTimeout
	}
	if err != nil {
		return nil, err
	}
	return rpcResult(msg)
}

func (c *rpcClient) exchangeStdio(req map[string]any, method string, ctx context.Context) (map[string]json.RawMessage, error) {
	id := strconv.Itoa(req["id"].(int))
	ch := make(chan wireReply, 1)
	c.pendingMu.Lock()
	if c.readErr != nil {
		err := c.readErr
		c.pendingMu.Unlock()
		return nil, err
	}
	c.pending[id] = &pendingRequest{reply: ch, normal: method != "initialize" && method != "subscriptions/listen"}
	c.pendingMu.Unlock()
	var err error
	if ctx.Done() != nil && c.writeDeadline != nil {
		err = c.sendStdioContext(ctx, req)
	} else {
		err = c.send(req)
	}
	if err != nil {
		c.pendingMu.Lock()
		c.removePending(id)
		c.pendingMu.Unlock()
		return nil, err
	}
	if method == "tools/call" {
		defer c.sentToolID.CompareAndSwap(int64(req["id"].(int)), 0)
	}
	var reply wireReply
	select {
	case reply = <-ch:
	case <-ctx.Done():
		if method == "tools/call" {
			// The cancellation names the ID on this connection.
			c.cancelStdio(req["id"].(int))
		}
		c.pendingMu.Lock()
		c.removePending(id)
		c.pendingMu.Unlock()
		return nil, ctx.Err()
	}
	if reply.cancel {
		c.cancelStdio(req["id"].(int))
	}
	if method == "tools/list" && reply.listErr != nil {
		return nil, reply.listErr
	}
	if reply.cancel {
		return nil, malformedRound
	}
	if c.sharedPeer {
		switch string(reply.msg["gx/malformed"]) {
		case "true":
			return nil, malformedRound
		case `"unanswered"`:
			if method == "tools/list" {
				return nil, errListUnanswered
			}
		case `"duplicate"`:
			if method == "tools/list" {
				return nil, errDuplicate
			}
		case `"unreadable"`:
			if method == "tools/list" {
				return nil, errListUnreadable
			}
		}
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

// Write one complete frame under the writer lock. An interrupted partial frame
// makes the stream unusable. A canceled wait for the writer leaves it intact.
func (c *rpcClient) sendStdioContext(ctx context.Context, value map[string]any) error {
	var frame bytes.Buffer
	if err := encodeMessage(&frame, value); err != nil {
		return err
	}
	select {
	case c.writeSlot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.writeSlot }()
	if err := ctx.Err(); err != nil {
		return err
	}
	reset := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { c.writeDeadline(time.Now()); close(reset) })
	n, err := c.in.Write(frame.Bytes())
	if !stop() {
		<-reset
		c.writeDeadline(time.Time{})
	}
	if n != frame.Len() && n > 0 {
		c.dead.Store(true)
		c.in.Close()
		return io.ErrShortWrite
	}
	if err == nil && n != frame.Len() {
		return io.ErrShortWrite
	}
	return err
}

func (c *rpcClient) cancelStdio(id int) {
	if c.writeDeadline == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = c.sendStdioContext(ctx, cancelMessage(id))
}

// Read notifications even while the user is considering an approval.
func (c *rpcClient) readStdio(lines *bufio.Scanner) {
	defer c.completions.endEditorWaits()
	var terminalErr error
	defer func() {
		c.pendingMu.Lock()
		defer c.pendingMu.Unlock()
		c.dead.Store(true)
		c.readErr = terminalErr
		for id, request := range c.pending {
			request.reply <- wireReply{err: terminalErr}
			c.removePending(id)
		}
	}()
	for lines.Scan() {
		line := lines.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		msg, why := decodeEnvelope(line)
		if why != nil {
			if c.startup != nil && !json.Valid(line) {
				c.startup.unexpected(line)
			}
			c.refuseStdioLine(line, why)
			continue
		}
		if c.sharedPeer && string(msg["method"]) == `"gx/replyTooLarge"` && msg["id"] == nil {
			terminalErr = errMessageTooLarge
			return
		}
		if c.sharedPeer && msg["method"] == nil && string(msg["gx/urlWaitUnavailable"]) == "true" {
			c.completions.unavailable(msg["id"])
		}
		if c.sharedPeer && string(msg["method"]) == `"gx/urlWaitUnavailable"` && msg["id"] == nil {
			p, _ := object(msg["params"])
			c.completions.unavailable(p["requestId"])
			continue
		}
		if c.sharedPeer && string(msg["method"]) == `"gx/urlCompleted"` && msg["id"] == nil {
			p, _ := object(msg["params"])
			var id string
			if jsonString(p["elicitationId"], &id) {
				c.completions.editorCompletedByOwner(p["requestId"], id)
			}
			continue
		}
		if c.sharedPeer && string(msg["method"]) == `"gx/urlsCompleted"` && msg["id"] == nil {
			p, _ := object(msg["params"])
			c.completions.completedByOwner(p["requestId"])
			continue
		}
		c.completions.observe(msg)
		if method := msg["method"]; method != nil {
			if err := c.direct.route(context.Background(), msg, func(_ context.Context, reply map[string]any) error { return c.send(reply) }); err != nil {
				terminalErr = err
				return
			}
			if msg["id"] == nil {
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
		id := responseID(msg["id"])
		if token, err := strconv.Atoi(id); err == nil {
			if w, ok := c.progress.Load(token); ok {
				w.(*progressWatch).seal()
			}
		}
		c.pendingMu.Lock()
		if request := c.pending[id]; request != nil {
			c.removePending(id)
			request.reply <- wireReply{msg: msg}
		}
		c.pendingMu.Unlock()
	}
	terminalErr = lines.Err()
	if terminalErr == nil {
		terminalErr = io.ErrUnexpectedEOF
	}
}
