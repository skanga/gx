// Installed by the socket-restricted integration build. The callback stays
// pending until the test submits a pasted URL or disconnects the terminal.
package mcp

import (
	"net"
	"sync"
)

type fixtureCallback struct {
	closed chan struct{}
	once   sync.Once
}

func (l *fixtureCallback) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 28321}
}
func (l *fixtureCallback) Accept() (net.Conn, error) { <-l.closed; return nil, net.ErrClosed }
func (l *fixtureCallback) Close() error              { l.once.Do(func() { close(l.closed) }); return nil }

func init() {
	listenLoginCallback = func(string, string) (net.Listener, error) { return &fixtureCallback{closed: make(chan struct{})}, nil }
}
