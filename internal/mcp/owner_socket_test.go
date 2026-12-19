//go:build unix || windows

package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// One discovery per server process. Keep stdin open until both clients leave.
func TestSocketOwnerServer(t *testing.T) {
	if os.Getenv("GX_SOCKET_OWNER_FIXTURE") != "yes" {
		return
	}
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var req ownerRequest
		if err := json.Unmarshal(scan.Bytes(), &req); err != nil {
			t.Fatal(err)
		}
		if req.Method != "server/discover" {
			continue
		}
		f, err := os.OpenFile("starts", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(f, os.Getpid())
		f.Close()
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"resultType\":\"complete\",\"supportedVersions\":[%q],\"capabilities\":{}}}\n", req.ID, modernVersion)
	}
}

func TestOwnerSocketSharesProcess(t *testing.T) {
	dir := t.TempDir()
	path, err := ownerPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if errors.Is(err, syscall.EPERM) {
		t.Skip("socket creation disabled")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	done := make(chan error, 1)
	go func() { done <- serveOwnerSocket(socket) }()
	checkSharedProcess(t, dir, func() (net.Conn, error) { return net.DialTimeout("unix", path, time.Second) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner did not exit")
	}
}

// Exercise the same two-client handshake even when the sandbox disables bind.
func TestOwnerPipeSharesProcess(t *testing.T) {
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	var wg sync.WaitGroup
	checkSharedProcess(t, t.TempDir(), func() (net.Conn, error) {
		peer, server := net.Pipe()
		wg.Add(1)
		go func() { defer wg.Done(); owner.serve(server) }()
		return peer, nil
	})
	wg.Wait()
}

func checkSharedProcess(t *testing.T, dir string, dial func() (net.Conn, error)) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GX_SOCKET_OWNER_FIXTURE": "yes"}
	if root := os.Getenv("SystemRoot"); root != "" {
		env["SystemRoot"] = root
	}
	a := attachment{Launch: launchSpec{Path: exe, Args: []string{exe, "-test.run=^TestSocketOwnerServer$"}, Dir: dir, Env: env}, Startup: 5 * time.Second}
	var clients []*connection
	for range 2 {
		peer, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		c := sharedConnection(peer, a)
		t.Cleanup(func() { peer.Close() })
		clients = append(clients, c)
		if err := c.withTimeout(context.Background(), 5*time.Second, func() error {
			version, _, err := c.attach()
			if err == nil && version != modernVersion {
				return fmt.Errorf("version %q", version)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "starts"))
	if err != nil || bytes.Count(data, []byte("\n")) != 1 {
		t.Fatalf("starts %q: %v", data, err)
	}
	for _, c := range clients {
		c.close()
	}
}
