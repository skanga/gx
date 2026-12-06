package mcp

import (
	"bufio"
	"bytes"
	"context"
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

var errModernWithoutDiscovery = errors.New("modern server does not implement discovery")

type httpWire struct {
	direct           *directSlot
	sentToolID       *atomic.Int64
	notice           func(map[string]json.RawMessage) bool
	listener         sync.WaitGroup
	stopLegacy       context.CancelFunc
	projections      map[string][]projection
	ctx              context.Context
	client           *http.Client
	server           *Server
	version, session string
}

func openHTTP(parent context.Context, s *Server) *connection {
	ctx, cancel := context.WithCancel(parent)
	w := &httpWire{projections: map[string][]projection{}, ctx: ctx, server: s, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	c := &rpcClient{http: w}
	w.direct = &c.direct
	w.notice = c.observe
	w.sentToolID = &c.sentToolID
	return &connection{rpcClient: c, interrupt: cancel, close: func() {
		defer func() { cancel(); w.listener.Wait() }()
		if w.stopLegacy != nil {
			w.stopLegacy()
			w.listener.Wait()
		}
		if w.session == "" || ctx.Err() != nil {
			return
		}
		end, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		req, err := w.newRequest(end, "DELETE", nil)
		if err == nil {
			resp, err := w.client.Do(req)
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
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if w.version != "" {
		req.Header.Set("Mcp-Protocol-Version", w.version)
	}
	if w.session != "" {
		req.Header.Set("Mcp-Session-Id", w.session)
	}
	return req, nil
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
	if resp, err := w.client.Do(req); err == nil {
		resp.Body.Close()
	}
}

func (w *httpWire) exchange(message map[string]any, modern bool) (map[string]json.RawMessage, error) {
	var payload bytes.Buffer
	if err := encodeMessage(&payload, message); err != nil {
		return nil, err
	}
	req, err := w.newRequest(w.ctx, "POST", &payload)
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
			req.GetBody = nil // Never replay an operation with an unknown outcome.
			req.Header.Set("Mcp-Name", encodeHeaderValue(name))
			if err := projectArguments(req.Header, w.projections[name], p["arguments"].(json.RawMessage)); err != nil {
				return nil, err
			}
		}
	}
	var cancelStream context.CancelCauseFunc
	if method == "tools/call" && !modern {
		var streamCtx context.Context
		streamCtx, cancelStream = context.WithCancelCause(req.Context())
		defer cancelStream(nil)
		req = req.WithContext(streamCtx)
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
	resp, err := w.client.Do(req)
	if err != nil {
		if w.ctx.Err() != nil {
			return nil, w.ctx.Err()
		}
		return nil, errors.New("MCP HTTP request failed")
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	statusErr := httpStatusError(status)
	if status < 200 || status >= 300 {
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
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
		if err != nil {
			return nil, errors.New("could not read MCP HTTP response")
		}
		if len(raw) > 4<<20 {
			return nil, errors.New("MCP HTTP response exceeds 4 MiB")
		}
		msg, err = object(raw)
		if err != nil {
			return nil, err
		}
	case "text/event-stream":
		msg, err = w.readEventResponse(resp.Body, id, req.Context(), cancelStream)
		if cause := context.Cause(req.Context()); cause != nil {
			return nil, cause
		}
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("unsupported MCP HTTP response content type")
	}
	if string(msg["jsonrpc"]) != `"2.0"` || string(msg["id"]) != id {
		return nil, errors.New("invalid MCP HTTP response envelope")
	}
	if method == "initialize" && msg["result"] != nil {
		session := resp.Header.Get("Mcp-Session-Id")
		if len(session) > 1024 || strings.IndexFunc(session, func(c rune) bool { return c < 33 || c > 126 }) >= 0 {
			return nil, errors.New("invalid MCP session ID")
		}
		w.session = session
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
		Error   struct {
			responseError
			Message string
		}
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
		return &failure.responseError
	case status == 404 || status == 405 || failure.Code == -32601 || failure.Code == -32004:
		return &responseError{Code: -32601}
	case (failure.Code == -32000 || failure.Code == -32600) && strings.Contains(strings.ToLower(failure.Message), "session"):
		return &responseError{Code: -32601}
	}
	return statusErr
}

// SSE accepts CR, LF and CRLF. Return as soon as the matching event finishes,
// including when the server keeps its response body open.
func (w *httpWire) readEventResponse(body io.Reader, id string, ctx context.Context, cancel context.CancelCauseFunc) (map[string]json.RawMessage, error) {
	var result map[string]json.RawMessage
	err := readEvents(io.LimitReader(body, (4<<20)+1), func(msg map[string]json.RawMessage) bool {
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
			w.notice(msg)
			return false
		}
		if string(msg["id"]) != id {
			return false
		}
		result = msg
		return true
	})
	return result, err
}

func readEvents(body io.Reader, visit func(map[string]json.RawMessage) bool) error {
	return readEventStream(body, visit, nil)
}

// Commit an event ID only once its complete SSE event has arrived.
func readEventStream(body io.Reader, visit func(map[string]json.RawMessage) bool, onEvent func(string)) error {
	reader := bufio.NewReader(body)
	var line, data bytes.Buffer
	skipLF := false
	event, eventID := "", ""
	for n := 0; n <= 4<<20; n++ {
		b, err := reader.ReadByte()
		if err != nil {
			return io.ErrUnexpectedEOF
		}
		if skipLF {
			skipLF = false
			if b == '\n' {
				continue
			}
		}
		if b != '\r' && b != '\n' {
			line.WriteByte(b)
			continue
		}
		skipLF = b == '\r'
		if line.Len() == 0 {
			if onEvent != nil && (data.Len() > 0 || eventID != "") {
				onEvent(eventID)
			}
			if data.Len() > 0 && (event == "" || event == "message") {
				msg, err := object(data.Bytes())
				if err != nil {
					return err
				}
				if visit(msg) {
					return nil
				}
			}
			n = 0
			data.Reset()
			event, eventID = "", ""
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
		case "id":
			if len(value) <= 1024 && strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r > 0x7e }) < 0 {
				eventID = value
			}
		}
		line.Reset()
	}
	return errors.New("MCP event stream exceeds 4 MiB")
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
	req.GetBody = nil
	resp, err := w.client.Do(req)
	if err != nil {
		return errors.New("could not send MCP response")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return httpStatusError(resp.StatusCode)
	}
	return nil
}
