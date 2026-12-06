package mcp

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
)

func supportsDirect(version string) bool { return version == "2025-06-18" || version == "2025-11-25" }

type directHandler func(context.Context, json.RawMessage) map[string]any

// A legacy stdio question carries no parent call ID. The transport owner
// serializes legacy tool calls so only the originating peer can receive one.
type directSlot struct {
	mu      sync.Mutex
	ctx     context.Context
	handle  directHandler
	pending map[string]context.CancelFunc
	wg      sync.WaitGroup
}

func (s *directSlot) begin(ctx context.Context, handle directHandler) func() {
	ctx, stop := context.WithCancel(ctx)
	s.mu.Lock()
	s.ctx, s.handle, s.pending = ctx, handle, make(map[string]context.CancelFunc)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.handle = nil
		stop()
		s.mu.Unlock()
		s.wg.Wait()
	}
}

func (s *directSlot) dispatch(c *rpcClient, id, params json.RawMessage) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handle == nil {
		return false
	}
	if len(s.pending) != 0 {
		return false
	}
	ctx, stop := context.WithCancel(s.ctx)
	key := string(id)
	s.pending[key] = stop
	s.wg.Add(1)
	go func(handle directHandler) {
		defer s.wg.Done()
		reply := handle(ctx, params)
		s.mu.Lock()
		delete(s.pending, key)
		active := ctx.Err() == nil
		stop()
		s.mu.Unlock()
		if active {
			reply["id"] = id
			reply["jsonrpc"] = "2.0"
			_ = c.send(reply)
		}
	}(s.handle)
	return true
}
func (s *directSlot) cancelRequest(id json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.pending[string(id)]; cancel != nil {
		cancel()
	}
}
func directError(code int, msg string) map[string]any {
	return map[string]any{"error": map[string]any{"code": code, "message": msg}}
}

func (c *rpcClient) legacyTool(ctx context.Context, server string, params map[string]any, confirm Confirmation) (map[string]json.RawMessage, error) {
	var cancelled atomic.Bool
	finish := c.direct.begin(ctx, func(questionCtx context.Context, raw json.RawMessage) map[string]any {
		form, err := parseInputParams(raw, c.legacyVersion)
		if err != nil {
			return directError(-32602, "Invalid elicitation parameters")
		}
		answer, err := confirm(questionCtx, server, form)
		if err != nil {
			return directError(-32603, "Elicitation interrupted")
		}
		response, err := inputResponse(form, answer)
		if err != nil {
			return directError(-32602, "Invalid elicitation response")
		}
		if answer.Action == "cancel" {
			cancelled.Store(true)
		}
		return map[string]any{"result": response}
	})
	result, err := c.call("tools/call", params)
	finish()
	if cancelled.Load() {
		return nil, ErrInputCancelled
	}
	return result, err
}
