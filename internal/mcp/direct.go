package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

func supportsDirect(version string) bool { return version == "2025-06-18" || version == "2025-11-25" }

type directQuestion func(context.Context) map[string]any

// A legacy stdio question carries no parent call ID. The transport owner
// serializes legacy tool calls so only the originating peer can receive one.
type directSlot struct {
	mu      sync.Mutex
	ctx     context.Context
	prepare func(json.RawMessage) directQuestion
	pending map[string]context.CancelFunc
	wg      sync.WaitGroup
}

func (s *directSlot) begin(ctx context.Context, prepare func(json.RawMessage) directQuestion) func() {
	ctx, stop := context.WithCancel(ctx)
	s.mu.Lock()
	s.ctx, s.prepare, s.pending = ctx, prepare, make(map[string]context.CancelFunc)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.prepare = nil
		stop()
		s.mu.Unlock()
		s.wg.Wait()
	}
}

// route handles server requests and cancellation while the transport keeps
// reading the original tools/call stream. Only an active call can prompt.
func (s *directSlot) route(ctx context.Context, msg map[string]json.RawMessage, send func(context.Context, map[string]any) error) error {
	method := string(msg["method"])
	id := msg["id"]
	if id == nil {
		if method == `"notifications/cancelled"` {
			p, _ := object(msg["params"])
			s.cancelRequest(p["requestId"])
		}
		return nil
	}
	if method == `"elicitation/create"` && s.dispatch(id, msg["params"], send) {
		return nil
	}
	reply := directError(-32601, "Method not found")
	if method == `"ping"` {
		reply = map[string]any{"result": struct{}{}}
	}
	reply["id"], reply["jsonrpc"] = id, "2.0"
	return send(ctx, reply)
}

func (s *directSlot) dispatch(id, params json.RawMessage, send func(context.Context, map[string]any) error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prepare == nil {
		return false
	}
	if len(s.pending) != 0 {
		return false
	}
	ctx, stop := context.WithCancel(s.ctx)
	key := string(id)
	s.pending[key] = stop
	s.wg.Add(1)
	handle := s.prepare(params)
	go func() {
		defer s.wg.Done()
		reply := handle(ctx)
		s.mu.Lock()
		delete(s.pending, key)
		active := ctx.Err() == nil
		s.mu.Unlock()
		defer stop()
		if active {
			reply["id"] = id
			reply["jsonrpc"] = "2.0"
			_ = send(ctx, reply)
		}
	}()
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
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result, err, retry := c.legacyToolAttempt(ctx, server, params, confirm)
		if !retry {
			return result, err
		}
	}
}

func (c *rpcClient) legacyToolAttempt(ctx context.Context, server string, params map[string]any, confirm Confirmation) (map[string]json.RawMessage, error, bool) {
	req := c.request("tools/call", params)
	var wait *urlWait
	if c.http != nil || c.version == "2025-11-25" {
		var release func()
		var editor *legacyEditorURLs
		if c.editorInput&EditorURL != 0 && (!c.sharedPeer || c.ownerRequiredURLs) {
			editor = &c.editorURLs
		}
		wait, release = c.completions.watchFor(req["id"].(int), editor)
		defer release()
	}
	result, err := c.legacyToolOnce(ctx, server, req, confirm)
	var failure *responseError
	if !errors.As(err, &failure) || failure.Code != -32042 {
		return result, err, false
	}
	if c.ownerURLCompletions && c.version == "2025-11-25" && c.editorInput.allows(EditorURL) {
		defer c.send(map[string]any{"jsonrpc": "2.0", "method": "gx/endURLWait", "params": map[string]any{"requestId": req["id"]}})
	}
	forms, parseErr := failure.urlForms()
	if parseErr == unsafeDestination {
		reportDeclinedInput(ctx, string(unsafeDestination))
	}
	if len(forms) > 0 && (c.version != "2025-11-25" || !c.editorInput.allows(EditorURL)) {
		reportDeclinedInput(ctx, "it asks for input that gx can't take here")
		return nil, err, false
	}
	if len(forms) == 0 {
		return nil, err, false
	}
	if c.editorInput != 0 {
		if wait.editor == nil || len(wait.reservations) != len(forms) || wait.ctx.Err() != nil || (c.http != nil && c.http.expired.Load()) {
			return nil, failure, false
		}
		err := c.waitForEditorURLs(ctx, server, forms, wait, confirm, failure)
		return nil, err, err == nil
	}
	for _, form := range forms {
		answer, askErr := confirm(ctx, server, form)
		if askErr != nil {
			return nil, askErr, false
		}
		if answer.Action != "accept" {
			return nil, failure, false
		}
	}
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	completed := func() bool { return wait != nil && context.Cause(wait.ctx) == errURLsCompleted }
	if wait != nil {
		unsubscribe := context.AfterFunc(wait.ctx, func() {
			if completed() {
				stop()
			}
		})
		defer unsubscribe()
	}
	if !completed() {
		answer, askErr := confirm(waitCtx, server, Form{ConfirmBrowserCompletion: true})
		if !completed() {
			if askErr != nil {
				return nil, askErr, false
			}
			if answer.Action != "accept" {
				return nil, failure, false
			}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err(), false
	}
	return nil, nil, true
}

// A -32042 reply holds the tool until the user accepts every URL and the
// server confirms each one. The editor receives one completion per consent.
func (c *rpcClient) waitForEditorURLs(ctx context.Context, server string, forms []Form, wait *urlWait, confirm Confirmation, failure error) error {
	// The wire request has already ended. Give its consent wait a separate
	// deadline and withdraw any unanswered editor prompt if the server goes away.
	consentCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	stop := context.AfterFunc(wait.ctx, cancel)
	defer stop()
	delivered := make(chan struct{}, len(forms))
	for _, f := range forms {
		answer, err := confirm(consentCtx, server, f)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if consentCtx.Err() != nil {
				return failure
			}
			return err
		}
		if consentCtx.Err() != nil || answer.Action != "accept" {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return failure
		}
		c.editorURLs.answer(wait.reservations[f.Browser.id], func() {
			if answer.OnComplete != nil {
				answer.OnComplete()
			}
			delivered <- struct{}{}
		})
	}
	for range forms {
		select {
		case <-consentCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return failure
		case <-delivered:
		}
	}
	if wait.ctx.Err() != nil {
		return failure
	}
	return ctx.Err()
}

func requiredURLForms(raw json.RawMessage) ([]Form, error) {
	var requests []json.RawMessage
	if len(raw) > 128<<10 || json.Unmarshal(raw, &requests) != nil || len(requests) > 16 {
		return nil, malformedRound
	}
	forms := make([]Form, 0, len(requests))
	for _, params := range requests {
		form, err := parseInputParams(params, "2025-11-25")
		if err != nil {
			return nil, err
		}
		if form.Browser == nil {
			return nil, malformedRound
		}
		forms = append(forms, form)
	}
	return forms, nil
}

func (c *rpcClient) legacyToolOnce(ctx context.Context, server string, req map[string]any, confirm Confirmation) (map[string]json.RawMessage, error) {
	defer c.watchTool(ctx, req)()
	if !supportsDirect(c.version) {
		return c.callRequest(req, "tools/call")
	}
	var cancelled atomic.Bool
	var reservations []*legacyEditorURL
	finish := c.direct.begin(ctx, func(raw json.RawMessage) directQuestion {
		form, parseErr := parseInputParams(raw, c.version)
		var reservation *legacyEditorURL
		if parseErr == nil && form.Browser != nil && c.editorInput != 0 && c.editorInput.allows(EditorURL) && (!c.sharedPeer || c.ownerEditorURLs) {
			reservation = c.editorURLs.reserve(form.Browser.id, nil)
			if reservation != nil {
				reservations = append(reservations, reservation)
			}
		}
		return func(questionCtx context.Context) map[string]any {
			if parseErr == unsafeDestination {
				reportDeclinedInput(questionCtx, string(unsafeDestination))
				return map[string]any{"result": map[string]string{"action": "decline"}}
			}
			if parseErr != nil {
				return directError(-32602, "Invalid elicitation parameters")
			}
			if c.editorInput != 0 && ((form.Browser != nil && reservation == nil) || (form.Browser == nil && !c.editorInput.allows(EditorForm))) {
				return directError(-32602, "Unsupported elicitation mode")
			}
			answer, err := confirm(questionCtx, server, form)
			if err != nil || questionCtx.Err() != nil {
				c.editorURLs.answer(reservation, nil)
				return directError(-32603, "Elicitation interrupted")
			}
			response, err := inputResponse(form, answer)
			if err != nil {
				c.editorURLs.answer(reservation, nil)
				return directError(-32602, "Invalid elicitation response")
			}
			if answer.Action == "cancel" {
				cancelled.Store(true)
			}
			var complete func()
			if answer.Action == "accept" {
				complete = answer.OnComplete
			}
			c.editorURLs.answer(reservation, complete)
			return map[string]any{"result": response}
		}
	})
	result, err := c.callRequest(req, "tools/call")
	finish()
	if err != nil || ctx.Err() != nil || cancelled.Load() {
		for _, item := range reservations {
			c.editorURLs.answer(item, nil)
		}
	}
	if cancelled.Load() {
		return nil, ErrInputCancelled
	}
	return result, err
}
