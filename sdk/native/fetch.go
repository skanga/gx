//go:build gxnode && (darwin || linux) && cgo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// Each request has at most one outstanding operation. Pull response chunks
// only when the provider reads them, including for concurrent model requests.
type fetchTransport struct {
	write   sync.Mutex
	encoder *json.Encoder
	mu      sync.Mutex
	next    uint64
	pending map[uint64]chan fetchReply
	done    chan struct{}
}

type fetchReply struct {
	ID      uint64
	Status  int
	Headers [][2]string
	Data    []byte
	Error   string
}

func newFetchTransport(out io.Writer, in io.Reader) *fetchTransport {
	t := &fetchTransport{encoder: json.NewEncoder(out), pending: make(map[uint64]chan fetchReply), done: make(chan struct{})}
	go func() {
		defer close(t.done)
		dec := json.NewDecoder(in)
		for {
			var reply fetchReply
			if dec.Decode(&reply) != nil {
				return
			}
			t.mu.Lock()
			ch := t.pending[reply.ID]
			t.mu.Unlock()
			if ch != nil {
				select {
				case ch <- reply:
				default:
					return
				}
			}
		}
	}()
	return t
}

type fetchBody struct {
	t       *fetchTransport
	ctx     context.Context
	id      uint64
	replies chan fetchReply
	closed  chan struct{}
	once    sync.Once
	pending []byte
}

func (b *fetchBody) send(message map[string]any) error {
	message["id"] = b.id
	b.t.write.Lock()
	defer b.t.write.Unlock()
	return b.t.encoder.Encode(message)
}

func (b *fetchBody) exchange(message map[string]any) (fetchReply, error) {
	if err := b.ctx.Err(); err != nil {
		return fetchReply{}, err
	}
	if err := b.send(message); err != nil {
		return fetchReply{}, err
	}
	select {
	case r := <-b.replies:
		if r.Error != "" {
			return fetchReply{}, errors.New(r.Error)
		}
		return r, nil
	case <-b.ctx.Done():
		return fetchReply{}, b.ctx.Err()
	case <-b.closed:
		return fetchReply{}, io.ErrClosedPipe
	case <-b.t.done:
		return fetchReply{}, io.ErrUnexpectedEOF
	}
}

func (b *fetchBody) Close() error {
	b.once.Do(func() {
		close(b.closed)
		b.t.mu.Lock()
		delete(b.t.pending, b.id)
		b.t.mu.Unlock()
		_ = b.send(map[string]any{"op": "close", "aborted": b.ctx.Err() != nil})
	})
	return nil
}

func (b *fetchBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(b.pending) == 0 {
		r, err := b.exchange(map[string]any{"op": "read"})
		if err != nil {
			return 0, err
		}
		if len(r.Data) == 0 {
			return 0, io.EOF
		}
		b.pending = r.Data
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

func (t *fetchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var data []byte
	if req.Body != nil {
		defer req.Body.Close()
		var err error
		data, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
	}
	t.mu.Lock()
	t.next++
	b := &fetchBody{t: t, id: t.next, ctx: req.Context(), replies: make(chan fetchReply, 1), closed: make(chan struct{})}
	t.pending[b.id] = b.replies
	t.mu.Unlock()
	r, err := b.exchange(map[string]any{"op": "fetch", "url": req.URL.String(), "method": req.Method, "headers": req.Header, "body": data})
	if err != nil {
		b.Close()
		return nil, err
	}
	if r.Status < 100 || r.Status > 599 {
		b.Close()
		return nil, errors.New("invalid host fetch status")
	}
	headers := make(http.Header)
	for _, pair := range r.Headers {
		headers.Add(pair[0], pair[1])
	}
	return &http.Response{Request: req, StatusCode: r.Status, Status: fmt.Sprintf("%d %s", r.Status, http.StatusText(r.Status)), Header: headers, ContentLength: -1, Body: b}, nil
}
