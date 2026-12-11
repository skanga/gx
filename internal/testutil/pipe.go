package testutil

import (
	"context"
	"net"
	"sync"
)

// Exercise a real HTTP server and transport even on builders that disable sockets.
type PipeListener struct {
	connections chan net.Conn
	stop        chan struct{}
	once        sync.Once
}

func NewPipeListener() *PipeListener {
	return &PipeListener{connections: make(chan net.Conn), stop: make(chan struct{})}
}
func (l *PipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connections:
		return c, nil
	case <-l.stop:
		return nil, net.ErrClosed
	}
}
func (l *PipeListener) Close() error   { l.once.Do(func() { close(l.stop) }); return nil }
func (l *PipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1455} }
func (l *PipeListener) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.connections <- server:
		return client, nil
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	case <-l.stop:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	}
}
