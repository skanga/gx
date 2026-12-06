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
			}
		}()
	}
	s.peers[peer] = true
	o.mu.Unlock()
	return s, func() {
		o.mu.Lock()
		delete(s.peers, peer)
		last := len(s.peers) == 0
		if last {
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
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	return scanner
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
	done := make(chan struct{})
	requests := make(chan ownerRequest, 2)
	var relay directRelay
	go func() {
		defer func() {
			close(done)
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
			if json.Unmarshal(scan.Bytes(), &next) != nil || (next.Method != "tools/list" && next.Method != "tools/call" && next.Method != "gx/endURLWait") {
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
	if server.err != nil {
		send(map[string]any{"id": req.ID, "result": map[string]any{"failure": server.err.Error()}})
		return
	}
	if send(map[string]any{"id": req.ID, "result": map[string]any{"version": server.version, "tools": server.tools, "instructions": server.conn.instructions, "urlCompletions": true}}) != nil {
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
				ctx, cancel := context.WithCancel(context.Background())
				finish := server.conn.direct.begin(ctx, func(ctx context.Context, raw json.RawMessage) map[string]any {
					if string(req.Params["forms"]) != "true" {
						return directError(-32601, "Method not found")
					}
					return relay.ask(ctx, raw, send, done)
				})
				if server.version == "2025-11-25" && string(req.Params["forms"]) == "true" && string(req.Params["urlCompletions"]) == "true" {
					waitRequest = next.ID
					wait, releaseWait = server.conn.completions.watch(upstream["id"].(int))
				}
				response, err = server.conn.exchangeStdio(upstream, next.Method, done)
				cancel()
				finish()
				<-server.legacyCalls
			} else {
				response, err = server.conn.exchangeStdio(upstream, next.Method, done)
			}
			if err != nil {
				return
			}
			reply := map[string]any{"id": next.ID}
			for _, key := range []string{"error", "result"} {
				if field := response[key]; field != nil {
					reply[key] = field
				}
			}
			if send(reply) != nil {
				peer.Close()
				return
			}
			if wait != nil && response["error"] != nil {
				go func(w *urlWait, id int) {
					select {
					case <-done:
						return
					case <-w.ctx.Done():
					}
					if context.Cause(w.ctx) != errURLsCompleted {
						return
					}
					if send(map[string]any{"method": "gx/urlsCompleted", "params": map[string]int{"requestId": id}}) != nil {
						peer.Close()
					}
				}(wait, next.ID)
			}
		}
	}
}

func sharedConnection(peer ownerStream, a attachment) *connection {
	client := &rpcClient{sharedPeer: true, in: peer, pending: make(map[string]chan wireReply)}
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
		result, err := client.call("gx/attach", map[string]any{"server": a, "forms": client.forms, "urlCompletions": true})
		if err != nil {
			return "", false, err
		}
		var version, failure string
		var tools bool
		if json.Unmarshal(result["failure"], &failure) == nil && failure != "" {
			return "", false, errors.New(failure)
		}
		if json.Unmarshal(result["version"], &version) != nil || json.Unmarshal(result["tools"], &tools) != nil {
			return "", false, errors.New("invalid MCP owner response")
		}
		client.ownerURLCompletions = string(result["urlCompletions"]) == "true"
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
