//go:build unix || windows

package mcp

import (
	"net"
	"sync"
	"time"
)

// Keep the owner alive while a peer is attached and briefly after the last
// disconnect so a restarting client can reconnect.
func serveOwnerSocket(socket *net.UnixListener) error {
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	var mu sync.Mutex
	active := 0

	socket.SetDeadline(time.Now().Add(5 * time.Second))
	for {
		peer, err := socket.Accept()
		mu.Lock()
		if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
			idle := active == 0
			mu.Unlock()
			if idle {
				return nil
			}
			continue
		}
		if err != nil {
			mu.Unlock()
			return err
		}
		active++
		socket.SetDeadline(time.Time{})
		mu.Unlock()
		go func() {
			owner.serve(peer)
			mu.Lock()
			active--
			if active == 0 {
				socket.SetDeadline(time.Now().Add(300 * time.Millisecond))
			}
			mu.Unlock()
		}()
	}
}
