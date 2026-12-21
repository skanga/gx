// The sandbox variant of the integration executable carries HTTP over inherited
// pipes connected to the fixture process. Production builds use the network.
package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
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
	// A streamed tool call needs a second connection to post its answer.
	transport.MaxConnsPerHost = 1
	var connections atomic.Int32
	runnerPipe := os.Getenv("GX_FIXTURE_RUNNER_PIPE") == "1"
	if !runnerPipe && os.Getenv("GX_FIXTURE_READ2") != "" {
		transport.MaxConnsPerHost = 2
	}
	transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
		suffix := ""
		if runnerPipe && len(os.Args) > 1 && os.Args[1] == "__gx_runner__" {
			suffix = "2"
		}
		if transport.MaxConnsPerHost == 2 {
			switch connections.Add(1) {
			case 1:
			case 2:
				suffix = "2"
			default:
				return nil, errors.New("fixture connections exhausted")
			}
		}
		r, err := strconv.Atoi(os.Getenv("GX_FIXTURE_READ" + suffix))
		if err != nil {
			return nil, err
		}
		w, err := strconv.Atoi(os.Getenv("GX_FIXTURE_WRITE" + suffix))
		if err != nil {
			return nil, err
		}
		return fixtureConn{os.NewFile(uintptr(r), "model reply"), os.NewFile(uintptr(w), "model request")}, nil
	}
	if os.Getenv("GX_FIXTURE_CONFIGURED_HTTP") == "1" {
		// Configured providers install a network dialer on a standard transport.
		// Supply the pipe transport as a custom RoundTripper for these tests.
		http.DefaultTransport = struct{ http.RoundTripper }{transport}
	}
}
