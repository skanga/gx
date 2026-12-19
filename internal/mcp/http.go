package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type httpStatusError int

func (s httpStatusError) Error() string { return fmt.Sprintf("MCP server returned HTTP %d", int(s)) }

// This marker is returned only for a rejected original POST. A 404 while
// fetching its response cannot establish whether the tool already ran.
var errForbiddenChallenge = fmt.Errorf("authentication required: %w", httpStatusError(http.StatusForbidden))

var errMoreScopes = fmt.Errorf("additional scope required: %w", errForbiddenChallenge)

func needsHTTPLogin(err error) bool {
	return errors.Is(err, httpStatusError(http.StatusUnauthorized)) || errors.Is(err, errForbiddenChallenge) || errors.Is(err, errRefreshRefused)
}

var errSessionRejected = fmt.Errorf("expired MCP session: %w", httpStatusError(http.StatusNotFound))

var errModernWithoutDiscovery = errors.New("modern server does not implement discovery")

type grantHashKey struct{}

type httpWire struct {
	storage, cwd     string
	direct           *directSlot
	sentToolID       *atomic.Int64
	peer             *rpcClient
	listener         sync.WaitGroup
	stopLegacy       context.CancelFunc
	ctx              context.Context
	client           *http.Client
	server           Server
	sessionMu        sync.RWMutex
	expired          atomic.Bool
	version, session string
}

func openHTTP(parent context.Context, s *Server) *connection {
	ctx, cancel := context.WithCancel(parent)
	w := &httpWire{ctx: ctx, server: *s, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	c := &rpcClient{http: w, pending: make(map[string]*pendingRequest), refusedGrace: 30 * time.Second}
	w.direct = &c.direct
	w.peer = c
	w.sentToolID = &c.sentToolID
	return &connection{rpcClient: c, interrupt: cancel, close: func() {
		defer func() { cancel(); w.listener.Wait() }()
		w.stopLegacyListener()
		if w.session == "" || w.expired.Load() || ctx.Err() != nil {
			return
		}
		end, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		req, err := w.newRequest(end, "DELETE", nil)
		if err == nil {
			resp, err := w.send(req, true)
			if err == nil {
				resp.Body.Close()
			}
		}
	}}
}

func (w *httpWire) newRequest(ctx context.Context, method string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, w.server.endpoint, body)
	if err != nil {
		return nil, errors.New("invalid HTTP MCP endpoint")
	}
	for k, v := range w.server.headers {
		req.Header.Set(k, v)
	}
	if w.storage != "" && req.Header.Get("Authorization") == "" {
		access, err := requestAccess(ctx, w.storage, w.cwd, w.server)
		if err != nil && !storeUnreadable(err) {
			return nil, err
		}
		if access.token != "" {
			req = req.WithContext(context.WithValue(ctx, grantHashKey{}, access.credentialHash))
			req.Header.Set("Authorization", "Bearer "+access.token)
		}
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w.sessionMu.RLock()
	defer w.sessionMu.RUnlock()
	if w.version != "" {
		req.Header.Set("Mcp-Protocol-Version", w.version)
	}
	if w.session != "" {
		req.Header.Set("Mcp-Session-Id", w.session)
	}
	return req, nil
}

// A 401 rejects this particular request before it runs. Only that response
// permits replaying a tool call or direct reply with a replacement credential.
func (w *httpWire) send(req *http.Request, allowTransportReplay bool) (*http.Response, error) {
	reopen := req.GetBody
	if !allowTransportReplay {
		req.GetBody = nil
	}
	resp, err := w.client.Do(req)
	if err != nil || w.storage == "" {
		return resp, err
	}
	status := resp.StatusCode
	forbidden := status == http.StatusForbidden && resp.Header.Get("WWW-Authenticate") != "" && bearerParameters(resp.Header)["error"] != "insufficient_scope"
	if status != http.StatusUnauthorized && !forbidden {
		return resp, nil
	}
	for name := range w.server.headers {
		if strings.EqualFold(name, "Authorization") {
			return resp, nil
		}
	}
	token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if token == "" {
		// A public server can work while the credential store is unreadable.
		// A challenge needs a fresh lookup in case the file has been repaired.
		_, encoded, readErr := readGrant(req.Context(), w.storage, w.cwd, w.server)
		if readErr != nil {
			resp.Body.Close()
			return nil, readErr
		}
		if encoded == "" {
			return resp, nil
		}
	}
	if forbidden || (req.Body != nil && reopen == nil) {
		return resp, nil
	}
	// The token endpoint can share a connection pool with the resource.
	resp.Body.Close()
	resp.Body = http.NoBody
	access, err := renewAccess(req.Context(), w.storage, w.cwd, w.server, token)
	if err != nil {
		return nil, err
	}
	if access.token == "" {
		if token == "" {
			return resp, nil
		}
		refusal := refusedLogin(w.server.Name, "saved", token, resp.Header)
		return nil, grantChallenge{refusal, access.credentialHash}
	}
	retry := req.Clone(context.WithValue(req.Context(), grantHashKey{}, access.credentialHash))
	retry.Header.Set("Authorization", "Bearer "+access.token)
	if reopen != nil {
		retry.Body, err = reopen()
		if err != nil {
			return nil, err
		}
	}
	resp, err = w.client.Do(retry)
	if err != nil {
		return nil, err
	}
	resp.Request = retry
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		refusal := refusedLogin(w.server.Name, "saved", access.token, resp.Header)
		return nil, grantChallenge{refusal, access.credentialHash}
	}
	return resp, err
}

// A legacy session receives an explicit cancellation POST. Modern HTTP
// signals cancellation by closing the exchange.
func (w *httpWire) cancelCall(id int) {
	ctx, cancel := context.WithTimeout(w.ctx, 200*time.Millisecond)
	defer cancel()
	var body bytes.Buffer
	if encodeMessage(&body, cancelMessage(id)) != nil {
		return
	}
	req, err := w.newRequest(ctx, "POST", &body)
	if err != nil {
		return
	}
	if resp, err := w.send(req, true); err == nil {
		resp.Body.Close()
	}
}

func (w *httpWire) exchange(message map[string]any, modern bool) (map[string]json.RawMessage, error) {
	return w.exchangeContext(w.ctx, message, modern, nil)
}

func (w *httpWire) exchangeContext(ctx context.Context, message map[string]any, modern bool, fields []projection) (map[string]json.RawMessage, error) {
	var payload bytes.Buffer
	if err := encodeMessage(&payload, message); err != nil {
		return nil, err
	}
	req, err := w.newRequest(ctx, "POST", &payload)
	if err != nil {
		return nil, err
	}
	method, _ := message["method"].(string)
	if modern {
		req.Header.Set("Mcp-Protocol-Version", modernVersion)
		req.Header.Set("Mcp-Method", method)
		if method == "tools/call" {
			p := message["params"].(map[string]any)
			name := p["name"].(string)
			req.Header.Set("Mcp-Name", encodeHeaderValue(name))
			if err := projectArguments(req.Header, fields, p["arguments"].(json.RawMessage)); err != nil {
				return nil, err
			}
		}
	}
	var cancelStream context.CancelCauseFunc
	if requestID, ok := message["id"].(int); ok && method != "initialize" && method != "subscriptions/listen" {
		streamCtx, cancel := context.WithCancelCause(req.Context())
		req = req.WithContext(streamCtx)
		id := strconv.Itoa(requestID)
		c := w.peer
		c.pendingMu.Lock()
		c.pending[id] = &pendingRequest{normal: true, cancelHTTP: cancel}
		c.pendingMu.Unlock()
		defer func() {
			c.pendingMu.Lock()
			c.removePending(id)
			c.pendingMu.Unlock()
			if !modern && context.Cause(streamCtx) == malformedRound {
				w.cancelCall(requestID)
			}
			cancel(nil)
		}()
		if method == "tools/call" && !modern {
			cancelStream = cancel
		}
	}
	if method == "tools/call" && !modern {
		id := int64(message["id"].(int))
		// A transport may report WroteRequest after Do has returned.
		// Claim this ID before sending and only publish it while still active.
		w.sentToolID.Store(-id)
		trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				w.sentToolID.CompareAndSwap(-id, id)
			}
		}}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		defer w.sentToolID.Store(0)
	}
	resp, err := w.send(req, method != "tools/call")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if needsHTTPLogin(err) || storeUnreadable(err) || errors.Is(err, errRefreshUnavailable) {
			return nil, err
		}
		return nil, errors.New("MCP HTTP request failed")
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	statusErr := httpStatusError(status)
	if status == http.StatusNotFound && !modern && req.Header.Get("Mcp-Session-Id") != "" && (method == "tools/call" || method == "tools/list") {
		w.expired.Store(true)
		return nil, errSessionRejected
	}
	if status < 200 || status >= 300 {
		if status == http.StatusForbidden && resp.Header.Get("WWW-Authenticate") != "" {
			challenge := errForbiddenChallenge
			if bearerParameters(resp.Header)["error"] == "insufficient_scope" {
				challenge = errMoreScopes
			}
			if resp.Request != nil {
				req = resp.Request
			}
			digest, _ := req.Context().Value(grantHashKey{}).([sha256.Size]byte)
			return nil, grantChallenge{challenge, digest}
		}
		if method == "tools/list" && status != http.StatusUnauthorized {
			refusal := catalogRefusal{reason: fmt.Sprintf("the server answered the list with HTTP %d", status)}
			if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
				refusal.reason += ", which is temporary"
				refusal.unavailable = status
			}
			return nil, refusal
		}
		if method != "server/discover" || (status != 400 && status != 404 && status != 405) {
			return nil, statusErr
		}
		return nil, discoveryFailure(status, resp.Body, message["id"].(int))
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return nil, errors.New("unsupported MCP HTTP response encoding")
	}
	if message["id"] == nil {
		return nil, nil
	}
	id := strconv.Itoa(message["id"].(int))
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var msg map[string]json.RawMessage
	switch typ {
	case "application/json":
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMessageBytes+1))
		if err != nil {
			return nil, errors.New("could not read MCP HTTP response")
		}
		if len(raw) > maxMessageBytes {
			return nil, errMessageTooLarge
		}
		var why error
		msg, why = decodeEnvelope(raw)
		if why != nil {
			return nil, malformedRound
		}
	case "text/event-stream":
		if !modern && (method == "tools/call" || method == "tools/list") {
			msg, err = w.legacyEventResponse(resp, id, req.Context(), cancelStream, method)
		} else {
			msg, err = w.readEventResponse(resp.Body, id, method, req.Context(), cancelStream, maxMessageBytes, nil)
		}
		if cause := context.Cause(req.Context()); cause != nil {
			return nil, cause
		}
		if err != nil {
			return nil, err
		}
	default:
		if method == "tools/list" {
			return nil, catalogRefusal{reason: "the list is not valid JSON"}
		}
		return nil, errors.New("unsupported MCP HTTP response content type")
	}
	if string(msg["jsonrpc"]) != `"2.0"` || responseID(msg["id"]) != id {
		return nil, errors.New("invalid MCP HTTP response envelope")
	}
	if method == "initialize" && msg["result"] != nil {
		session := resp.Header.Get("Mcp-Session-Id")
		if len(session) > 1024 || strings.IndexFunc(session, func(c rune) bool { return c < 33 || c > 126 }) >= 0 {
			return nil, errors.New("invalid MCP session ID")
		}
		w.sessionMu.Lock()
		w.session = session
		w.sessionMu.Unlock()
	}
	return msg, nil
}

// The discovery probe is the only request that can fall back to initialize.
func discoveryFailure(status int, r io.Reader, id int) error {
	statusErr := httpStatusError(status)
	body, err := io.ReadAll(io.LimitReader(r, 65537))
	if err != nil || len(body) > 65536 {
		return statusErr
	}
	var envelope struct {
		Version string `json:"jsonrpc"`
		ID      json.RawMessage
		Error   responseError
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Version != "2.0" {
		if status == 404 || status == 405 {
			return &responseError{Code: -32601}
		}
		return statusErr
	}
	if len(envelope.ID) > 0 && string(envelope.ID) != "null" && string(envelope.ID) != strconv.Itoa(id) {
		return statusErr
	}
	failure := envelope.Error
	switch {
	case status == 404 && failure.Code == -32601:
		return errModernWithoutDiscovery
	case failure.Code == -32022:
		return &failure
	case status == 404 || status == 405 || failure.Code == -32601 || failure.Code == -32004:
		return &responseError{Code: -32601}
	case (failure.Code == -32000 || failure.Code == -32600) && strings.Contains(strings.ToLower(failure.Message), "session"):
		return &responseError{Code: -32601}
	}
	return statusErr
}

// A broken POST response is resumed by GET on its last complete event.
// Neither a listener cursor nor a new tools/call can recover this response.
func (w *httpWire) legacyEventResponse(resp *http.Response, id string, ctx context.Context, cancel context.CancelCauseFunc, method string) (map[string]json.RawMessage, error) {
	cursor := ""
	delay := time.Second
	for resumes := 0; ; resumes++ {
		msg, err := w.readEventResponse(resp.Body, id, method, ctx, cancel, maxMessageBytes, func(event streamEvent) {
			if event.id != "" {
				cursor = event.id
			}
			if event.hasRetry {
				delay = event.retry
			}
		})
		// exchange owns the original POST body.
		if resumes > 0 {
			resp.Body.Close()
		}
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			return msg, err
		}
		if cursor == "" || resumes == 2 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		req, err := w.newRequest(ctx, http.MethodGet, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Last-Event-ID", cursor)
		resp, err = w.send(req, true)
		if err != nil {
			break
		}
		if !isEventStream(resp) {
			if resp.StatusCode == http.StatusNotFound && req.Header.Get("Mcp-Session-Id") != "" {
				w.expired.Store(true)
			}
			resp.Body.Close()
			break
		}
	}
	if method == "tools/call" {
		return nil, &lostToolCall{cause: io.ErrUnexpectedEOF}
	}
	return nil, io.ErrUnexpectedEOF
}

// SSE accepts CR, LF and CRLF. Return as soon as the matching event finishes,
// including when the server keeps its response body open.
func (w *httpWire) readEventResponse(body io.Reader, id, method string, ctx context.Context, cancel context.CancelCauseFunc, limit int, onEvent func(streamEvent)) (map[string]json.RawMessage, error) {
	var result map[string]json.RawMessage
	var listErr error
	err := readEventStream(body, func(reply wireReply) bool {
		msg := reply.msg
		if msg["method"] != nil {
			if cancel != nil && supportsDirect(w.version) && string(msg["jsonrpc"]) == `"2.0"` {
				err := w.direct.route(ctx, msg, func(replyCtx context.Context, reply map[string]any) error {
					err := w.postReply(replyCtx, reply)
					if err != nil && replyCtx.Err() == nil {
						cancel(err)
					}
					return err
				})
				if err != nil {
					return true
				}
				if msg["id"] != nil {
					return false
				}
			}
			w.peer.observe(msg)
			return false
		}
		if responseID(msg["id"]) != id {
			return false
		}
		if method == "tools/list" {
			listErr = reply.listErr
		}
		result = msg
		return true
	}, limit, onEvent, func() {
		c := w.peer
		c.pendingMu.Lock()
		defer c.pendingMu.Unlock()
		c.armRefusal(id, c.pending[id])
	})
	if listErr != nil {
		return nil, listErr
	}
	return result, err
}

func readEvents(body io.Reader, visit func(map[string]json.RawMessage) bool) error {
	return readEventStream(body, func(reply wireReply) bool { return visit(reply.msg) }, maxMessageBytes, nil, nil)
}

type streamEvent struct {
	id       string
	retry    time.Duration
	hasRetry bool
}

// Commit an event ID only once its complete SSE event has arrived.
func readEventStream(body io.Reader, visit func(wireReply) bool, limit int, onEvent func(streamEvent), refused func()) error {
	reader := bufio.NewReader(body)
	var line, data bytes.Buffer
	skipLF := false
	event := ""
	var meta streamEvent
	n := 0
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return io.ErrUnexpectedEOF
		}
		n++
		if n > limit {
			return fmt.Errorf("MCP server reply was larger than gx reads in one message (%d MiB), so gx dropped it", limit>>20)
		}
		if skipLF {
			skipLF = false
			if b == '\n' {
				if n == 1 {
					n = 0
				} // LF following a CR that ended the previous event.
				continue
			}
		}
		if b != '\r' && b != '\n' {
			line.WriteByte(b)
			continue
		}
		skipLF = b == '\r'
		if line.Len() == 0 {
			if onEvent != nil && (data.Len() > 0 || meta.id != "" || meta.hasRetry) {
				onEvent(meta)
			}
			if data.Len() > 1 && (event == "" || event == "message") {
				raw := bytes.TrimSuffix(data.Bytes(), []byte{'\n'})
				msg, why := decodeEnvelope(raw)
				reply := wireReply{msg: msg}
				if why != nil {
					if id := refusedResponseID(raw); id != "" {
						reply = malformedReply(raw, why)
						reply.msg["id"] = json.RawMessage(id)
						reply.msg["jsonrpc"] = json.RawMessage(`"2.0"`)
					} else if refused != nil {
						refused()
					}
				}
				if reply.msg != nil && visit(reply) {
					return nil
				}
			}
			n = 0
			data.Reset()
			event, meta = "", streamEvent{}
			continue
		}
		field, value, _ := strings.Cut(line.String(), ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "data":
			data.WriteString(value)
			data.WriteByte('\n')
		case "event":
			event = value
		case "retry":
			if value != "" && strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
				ms, _ := strconv.ParseUint(value, 10, 32) // Saturate an out-of-range decimal.
				meta.retry = time.Duration(ms) * time.Millisecond
				meta.hasRetry = true
			}
		case "id":
			if len(value) <= 1024 && strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r > 0x7e }) < 0 {
				meta.id = value
			}
		}
		line.Reset()
	}
}

// A response to a server request is a separate POST on the same session.
// It has no method or client request ID and cannot start a new tool call.
func (w *httpWire) postReply(ctx context.Context, reply map[string]any) error {
	var body bytes.Buffer
	if err := encodeMessage(&body, reply); err != nil {
		return err
	}
	req, err := w.newRequest(ctx, "POST", &body)
	if err != nil {
		return err
	}
	resp, err := w.send(req, false)
	if err != nil {
		return errors.New("could not send MCP response")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return httpStatusError(resp.StatusCode)
	}
	return nil
}
