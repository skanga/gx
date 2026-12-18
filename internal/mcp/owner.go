package mcp

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"
)

type attachment struct {
	Launch                  launchSpec
	Name, Source, Workspace string
	Startup                 time.Duration
}

type sharedOwner struct {
	mu      sync.Mutex
	servers map[[32]byte]*ownedServer
}

type ownedServer struct {
	legacyCalls chan struct{}
	cancel      context.CancelFunc
	ready       chan struct{}
	conn        *connection
	version     string
	tools       bool
	err         error
	peers       map[chan struct{}]bool
}

func (o *sharedOwner) acquire(a attachment, peer chan struct{}, forms bool) (*ownedServer, func()) {
	data, _ := json.Marshal(a)
	key := sha256.Sum256(data)
	o.mu.Lock()
	s := o.servers[key]
	if s != nil {
		select {
		case <-s.ready:
			if s.conn != nil && s.conn.dead.Load() {
				s = nil
			}
		default:
		}
	}
	if s == nil {
		ctx, cancel := context.WithCancel(context.Background())
		s = &ownedServer{legacyCalls: make(chan struct{}, 1), cancel: cancel, ready: make(chan struct{}), peers: map[chan struct{}]bool{}}
		o.servers[key] = s
		go func() {
			defer close(s.ready)
			s.conn, s.err = a.Launch.open(context.Background(), func() {
				o.mu.Lock()
				defer o.mu.Unlock()
				for ch := range s.peers {
					select {
					case ch <- struct{}{}:
					default:
					}
				}
			})
			if s.err == nil {
				s.conn.forms = forms
				s.err = s.conn.withTimeout(ctx, a.Startup, func() error {
					var err error
					s.version, s.tools, err = s.conn.discover()
					return err
				})
				if s.err != nil {
					s.conn.close()
				}
				s.err = s.conn.startup.finish(s.err, a.Launch.Env)
			}
		}()
	}
	s.peers[peer] = true
	o.mu.Unlock()
	return s, func() {
		o.mu.Lock()
		delete(s.peers, peer)
		last := len(s.peers) == 0
		if last && o.servers[key] == s {
			delete(o.servers, key)
		}
		o.mu.Unlock()
		if last {
			s.cancel()
			<-s.ready
			if s.conn != nil {
				s.conn.close()
			}
		}
	}
}

func wireScanner(r io.Reader) *bufio.Scanner {
	return messageScanner(r, maxMessageBytes+64<<10)
}

type ownerRequest struct {
	ID     int
	Method string
	Params map[string]json.RawMessage
}

type ownerStream interface {
	io.ReadWriteCloser
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

func (o *sharedOwner) serve(peer ownerStream) {
	defer peer.Close()
	scan := wireScanner(peer)
	var req ownerRequest
	if !scan.Scan() || json.Unmarshal(scan.Bytes(), &req) != nil || req.Method != "gx/attach" {
		return
	}
	var a attachment
	if json.Unmarshal(req.Params["server"], &a) != nil || len(a.Launch.Args) == 0 || a.Startup <= 0 {
		return
	}
	changes := make(chan struct{}, 1)
	server, release := o.acquire(a, changes, string(req.Params["forms"]) == "true")
	var releaseOnce sync.Once
	defer releaseOnce.Do(release)
	finished := make(chan struct{})
	defer close(finished)
	peerCtx, cancelPeer := context.WithCancel(context.Background())
	defer cancelPeer()
	done := peerCtx.Done()
	requests := make(chan ownerRequest, 64)
	var relay directRelay
	go func() {
		defer func() {
			cancelPeer()
			// Let the active exchange send its upstream cancellation before
			// releasing the last peer. A stalled write still needs teardown.
			select {
			case <-finished:
			case <-time.After(250 * time.Millisecond):
				releaseOnce.Do(release)
			}
		}()
		for scan.Scan() {
			var response map[string]json.RawMessage
			if json.Unmarshal(scan.Bytes(), &response) != nil {
				return
			}
			if response["method"] == nil {
				relay.deliver(response)
				continue
			}
			var next ownerRequest
			if json.Unmarshal(scan.Bytes(), &next) != nil || (next.Method != "tools/list" && next.Method != "tools/call" && next.Method != "gx/endURLWait" && next.Method != "notifications/cancelled") {
				return
			}
			select {
			case requests <- next:
			default:
				return
			}
		}
	}()
	select {
	case <-server.ready:
	case <-done:
		return
	}

	var writeMu sync.Mutex
	send := func(msg map[string]any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		peer.SetWriteDeadline(time.Now().Add(5 * time.Second))
		msg["jsonrpc"] = "2.0"
		return encodeMessage(peer, msg)
	}
	exchange := func(ctx context.Context, upstream map[string]any, next ownerRequest) (map[string]json.RawMessage, error) {
		if next.Method == "tools/call" {
			defer server.conn.watchProgress(upstream["id"].(int), func(n progressNote) {
				params := map[string]any{"progressToken": next.ID, "progress": n.value}
				if n.total != nil {
					params["total"] = *n.total
				}
				if n.message != nil {
					params["message"] = *n.message
				}
				if send(map[string]any{"method": "notifications/progress", "params": params}) != nil {
					peer.Close()
				}
			})()
		}
		response, err := server.conn.exchangeStdio(upstream, next.Method, ctx)
		var malformed json.RawMessage
		switch err {
		case malformedRound:
			malformed = json.RawMessage("true")
		case errListUnanswered:
			malformed = json.RawMessage(`"unanswered"`)
		case errDuplicate:
			malformed = json.RawMessage(`"duplicate"`)
		case errListUnreadable:
			malformed = json.RawMessage(`"unreadable"`)
		}
		if malformed != nil {
			return map[string]json.RawMessage{"gx/malformed": malformed, "result": json.RawMessage("{}")}, nil
		}
		delete(response, "gx/malformed")
		return response, err
	}
	if server.err != nil {
		var diag *startupDiagnostic
		send(map[string]any{"id": req.ID, "result": map[string]any{"failure": server.err.Error(), "startupDiagnostic": errors.As(server.err, &diag), "timeout": errors.Is(server.err, context.DeadlineExceeded)}})
		return
	}
	editorURLs := string(req.Params["editorURLs"]) == "true" && string(req.Params["forms"]) == "true"
	if editorURLs {
		defer server.conn.editorURLs.detach(peerCtx)
	}
	requiredURLs := editorURLs && string(req.Params["requiredURLs"]) == "true"
	parallel := server.conn.independentCalls() && string(req.Params["requestCancellation"]) == "true"
	if send(map[string]any{"id": req.ID, "result": map[string]any{"requestCancellation": parallel, "version": server.version, "tools": server.tools, "instructions": server.conn.instructions, "urlCompletions": true, "editorURLs": true, "requiredURLs": true}}) != nil {
		return
	}
	go func() {
		for {
			select {
			case <-done:
				return
			case <-changes:
				if send(map[string]any{"method": "notifications/tools/list_changed"}) != nil {
					peer.Close()
					return
				}
			}
		}
	}()
	inFlight := make(chan struct{}, 64)
	var active sync.Map // peer request ID -> upstream call cancellation
	var workers sync.WaitGroup
	defer func() { cancelPeer(); workers.Wait() }()
	var releaseWait func()
	var waitRequest int
	defer func() {
		if releaseWait != nil {
			releaseWait()
		}
	}()
	for {
		select {
		case <-done:
			return
		case next := <-requests:
			if next.Method == "notifications/cancelled" {
				var id int
				if !parallel || json.Unmarshal(next.Params["requestId"], &id) != nil {
					return
				}
				if fn, ok := active.Load(id); ok {
					fn.(context.CancelFunc)()
				}
				continue
			}
			if next.Method == "gx/endURLWait" {
				if releaseWait != nil && string(next.Params["requestId"]) == strconv.Itoa(waitRequest) {
					releaseWait()
					releaseWait = nil
				}
				continue
			}
			if next.Method == "tools/call" && releaseWait != nil {
				releaseWait()
				releaseWait = nil
			}
			var wait *urlWait
			params := make(map[string]any, len(next.Params))
			for k, v := range next.Params {
				params[k] = v
			}
			upstream := server.conn.request(next.Method, params)
			if server.conn.modern {
				var meta map[string]json.RawMessage
				if json.Unmarshal(next.Params["_meta"], &meta) == nil && meta["io.modelcontextprotocol/clientCapabilities"] != nil {
					params["_meta"].(map[string]any)["io.modelcontextprotocol/clientCapabilities"] = meta["io.modelcontextprotocol/clientCapabilities"]
				}
			}
			if parallel && next.Method == "tools/call" {
				select {
				case inFlight <- struct{}{}:
				default:
					if send(map[string]any{"id": next.ID, "error": map[string]any{"code": -32000, "message": "too many active calls on this owner connection"}}) != nil {
						return
					}
					continue
				}
				ctx, cancel := context.WithCancel(peerCtx)
				if _, duplicate := active.LoadOrStore(next.ID, cancel); duplicate {
					cancel()
					return
				}
				workers.Add(1)
				go func(id int) {
					defer workers.Done()
					defer func() { <-inFlight }()
					defer active.Delete(id)
					defer cancel()
					response, err := exchange(ctx, upstream, next)
					if ctx.Err() != nil {
						return
					}
					if errors.Is(err, errMessageTooLarge) {
						send(map[string]any{"method": "gx/replyTooLarge"})
					}
					if err != nil || send(ownerReply(id, response)) != nil {
						peer.Close()
					}
				}(next.ID)
				continue
			}
			var response map[string]json.RawMessage
			var err error
			if supportsDirect(server.version) && next.Method == "tools/call" {
				select {
				case server.legacyCalls <- struct{}{}:
				case <-done:
					return
				}
				select {
				case <-done:
					<-server.legacyCalls
					return
				default:
				}
				finish := relay.beginCall(peerCtx, server, req, send, editorURLs)
				if server.version == "2025-11-25" && string(req.Params["forms"]) == "true" && string(req.Params["urlCompletions"]) == "true" {
					waitRequest = next.ID
					var editor *legacyEditorURLs
					if requiredURLs {
						editor = &server.conn.editorURLs
					}
					wait, releaseWait = server.conn.completions.watchFor(upstream["id"].(int), editor)
				}
				response, err = exchange(peerCtx, upstream, next)
				finish(err != nil || response["error"] != nil)
				<-server.legacyCalls
			} else {
				response, err = exchange(peerCtx, upstream, next)
			}
			if err != nil {
				if errors.Is(err, errMessageTooLarge) {
					send(map[string]any{"method": "gx/replyTooLarge"})
				}
				return
			}
			reply := ownerReply(next.ID, response)
			if wait != nil && wait.editor != nil && context.Cause(wait.ctx) == errURLsUnavailable {
				reply["gx/urlWaitUnavailable"] = true
			}
			if send(reply) != nil {
				peer.Close()
				return
			}
			if wait != nil && wait.editor != nil && len(wait.reservations) > 0 && response["error"] != nil {
				requestID := next.ID
				for id, p := range wait.reservations {
					wait.editor.answer(p, func() {
						if send(map[string]any{"method": "gx/urlCompleted", "params": map[string]any{"requestId": requestID, "elicitationId": id}}) != nil {
							peer.Close()
						}
					})
				}
			}
			if wait != nil && response["error"] != nil {
				go func(w *urlWait, id int) {
					select {
					case <-done:
						return
					case <-w.ctx.Done():
					}
					method := "gx/urlsCompleted"
					if w.editor != nil {
						if context.Cause(w.ctx) != errURLsUnavailable {
							return
						}
						method = "gx/urlWaitUnavailable"
					} else if context.Cause(w.ctx) != errURLsCompleted {
						return
					}
					if send(map[string]any{"method": method, "params": map[string]int{"requestId": id}}) != nil {
						peer.Close()
					}
				}(wait, next.ID)
			}
		}
	}
}

func ownerReply(id int, response map[string]json.RawMessage) map[string]any {
	reply := map[string]any{"id": id}
	for _, key := range []string{"error", "result", "gx/malformed"} {
		if field := response[key]; field != nil {
			reply[key] = field
		}
	}
	return reply
}

func sharedConnection(peer ownerStream, a attachment) *connection {
	client := newStdioClient(peer)
	client.sharedPeer = true
	done := make(chan struct{})
	go func() { defer close(done); client.readStdio(wireScanner(peer)) }()
	detach := func() {
		if unix, ok := peer.(interface{ CloseWrite() error }); ok {
			peer.SetReadDeadline(time.Now().Add(time.Second))
			if unix.CloseWrite() == nil {
				<-done
			}
		}
		peer.Close()
	}
	return &connection{rpcClient: client, interrupt: detach, close: func() { detach(); <-done }, attach: func() (string, bool, error) {
		result, err := client.call("gx/attach", map[string]any{"server": a, "forms": client.forms, "urlCompletions": client.editorInput.allows(EditorURL), "requiredURLs": client.editorInput&EditorURL != 0, "editorURLs": client.editorInput&EditorURL != 0, "requestCancellation": true})
		if err != nil {
			return "", false, err
		}
		var version, failure string
		var tools bool
		if json.Unmarshal(result["failure"], &failure) == nil && failure != "" {
			if string(result["startupDiagnostic"]) == "true" {
				var cause error
				if string(result["timeout"]) == "true" {
					cause = context.DeadlineExceeded
				}
				return "", false, &startupDiagnostic{failure, cause}
			}
			return "", false, errors.New(failure)
		}
		if json.Unmarshal(result["version"], &version) != nil || json.Unmarshal(result["tools"], &tools) != nil {
			return "", false, errors.New("invalid MCP owner response")
		}
		client.ownerRequestCancellation = string(result["requestCancellation"]) == "true"
		client.ownerURLCompletions = string(result["urlCompletions"]) == "true"
		client.ownerRequiredURLs = string(result["requiredURLs"]) == "true"
		client.ownerEditorURLs = string(result["editorURLs"]) == "true"
		client.keepInstructions(result)
		client.version = version
		client.modern = version == modernVersion
		return version, tools, nil
	}}
}

// The ID namespace on each peer is independent of the upstream server's IDs.
// A late reply from a cancelled prompt must never answer a subsequent prompt.
type directRelay struct {
	mu    sync.Mutex
	next  uint64
	id    string
	reply chan map[string]any
}

func (r *directRelay) deliver(msg map[string]json.RawMessage) {
	var id string
	if json.Unmarshal(msg["id"], &id) != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reply == nil || id != r.id {
		return
	}
	var reply map[string]any
	switch {
	case msg["result"] != nil && msg["error"] == nil:
		reply = map[string]any{"result": msg["result"]}
	case msg["error"] != nil && msg["result"] == nil:
		reply = map[string]any{"error": msg["error"]}
	default:
		reply = directError(-32603, "Invalid peer response")
	}
	select {
	case r.reply <- reply:
	default:
	}
}
func (r *directRelay) ask(ctx context.Context, params json.RawMessage, send func(map[string]any) error, done <-chan struct{}) map[string]any {
	reply := make(chan map[string]any, 1)
	r.mu.Lock()
	r.next++
	id := "gx-question-" + strconv.FormatUint(r.next, 10)
	r.id, r.reply = id, reply
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.reply = nil; r.mu.Unlock() }()
	if send(map[string]any{"method": "elicitation/create", "id": id, "params": params}) != nil {
		return directError(-32603, "Peer disconnected")
	}
	select {
	case result := <-reply:
		return result
	case <-done:
		return directError(-32603, "Peer disconnected")
	case <-ctx.Done():
		_ = send(map[string]any{"method": "notifications/cancelled", "params": map[string]string{"requestId": id}})
		return directError(-32603, "Elicitation interrupted")
	}
}

// Register the upstream URL before forwarding its question. Only the peer that
// accepts the question can receive a later completion for this source ID.
func (r *directRelay) beginCall(peerCtx context.Context, server *ownedServer, req ownerRequest, send func(map[string]any) error, editorURLs bool) func(bool) {
	ctx, cancel := context.WithCancel(peerCtx)
	var reservations []*legacyEditorURL
	finish := server.conn.direct.begin(ctx, func(raw json.RawMessage) directQuestion {
		var p *legacyEditorURL
		if editorURLs && server.version == "2025-11-25" {
			form, err := parseInputParams(raw, server.version)
			if err == nil && form.Browser != nil {
				p = server.conn.editorURLs.reserve(form.Browser.id, peerCtx)
				if p == nil {
					return func(context.Context) map[string]any { return directError(-32602, "Unavailable elicitation ID") }
				}
				reservations = append(reservations, p)
			}
		}
		return func(ctx context.Context) map[string]any {
			if string(req.Params["forms"]) != "true" {
				return directError(-32601, "Method not found")
			}
			reply := r.ask(ctx, raw, send, peerCtx.Done())
			if p != nil {
				result, _ := reply["result"].(json.RawMessage)
				fields, _ := object(result)
				var forward func()
				if string(fields["action"]) == `"accept"` && ctx.Err() == nil {
					forward = func() {
						_ = send(map[string]any{"method": "notifications/elicitation/complete", "params": map[string]string{"elicitationId": p.id}})
					}
				}
				server.conn.editorURLs.answer(p, forward)
			}
			return reply
		}
	})
	return func(failed bool) {
		cancel()
		finish()
		if failed {
			for _, p := range reservations {
				server.conn.editorURLs.answer(p, nil)
			}
		}
	}
}
