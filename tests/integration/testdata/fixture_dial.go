// The sandbox variant of the integration executable carries HTTP over inherited
// pipes connected to the fixture process. Production builds use the network.
package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

type fixtureConn struct{ reader, writer *os.File }

func (c fixtureConn) Read(p []byte) (int, error)         { return c.reader.Read(p) }
func (c fixtureConn) Write(p []byte) (int, error)        { return c.writer.Write(p) }
func (c fixtureConn) Close() error                       { c.writer.Close(); return c.reader.Close() }
func (fixtureConn) LocalAddr() net.Addr                  { return &net.UnixAddr{Name: "gx", Net: "pipe"} }
func (fixtureConn) RemoteAddr() net.Addr                 { return &net.UnixAddr{Name: "fixture", Net: "pipe"} }
func (c fixtureConn) SetReadDeadline(t time.Time) error  { return c.reader.SetReadDeadline(t) }
func (c fixtureConn) SetWriteDeadline(t time.Time) error { return c.writer.SetWriteDeadline(t) }
func (c fixtureConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}
func init() {
	transport := http.DefaultTransport.(*http.Transport)
	transport.Proxy = nil
	// The fallback fixture provides one connection per child.
	transport.MaxConnsPerHost = 1
	transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
		r, err := strconv.Atoi(os.Getenv("GX_FIXTURE_READ"))
		if err != nil {
			return nil, err
		}
		w, err := strconv.Atoi(os.Getenv("GX_FIXTURE_WRITE"))
		if err != nil {
			return nil, err
		}
		return fixtureConn{os.NewFile(uintptr(r), "model reply"), os.NewFile(uintptr(w), "model request")}, nil
	}
}
