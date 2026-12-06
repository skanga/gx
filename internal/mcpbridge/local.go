package mcpbridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type envelope struct {
	Token   string
	Request Request
}

func listenLocal(network, address string) (*Bridge, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(secret[:])
	l, err := net.Listen(network, address)
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	requests := make(chan Request, pendingRequests)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.SetReadDeadline(time.Now().Add(time.Second))
			var msg envelope
			// Read one newline-delimited request before handing the connection to the shell.
			line, err := bufio.NewReader(io.LimitReader(c, maxRequest+1)).ReadBytes('\n')
			if err != nil || len(line) > maxRequest || json.Unmarshal(line, &msg) != nil || subtle.ConstantTimeCompare([]byte(msg.Token), []byte(token)) != 1 {
				c.Close()
				continue
			}
			msg.Request.reply = c
			select {
			case requests <- msg.Request:
			case <-done:
				c.Close()
				return
			}
		}
	}()
	endpoint := network + ":" + l.Addr().String() + "/" + token
	return &Bridge{Requests: requests, attach: func(cmd *exec.Cmd) { cmd.Env = append(cmd.Env, Env+"="+endpoint) }, close: func() {
		close(done)
		l.Close()
		<-finished
		discardPending(requests)
	}}, nil
}

func dialLocal(ctx context.Context, req Request) (channel, error) {
	network, endpoint, _ := strings.Cut(os.Getenv(Env), ":")
	cut := strings.LastIndexByte(endpoint, '/')
	if cut < 0 || len(endpoint[cut+1:]) != 64 {
		return nil, errors.New(outside)
	}
	addr, token := endpoint[:cut], endpoint[cut+1:]
	switch network {
	case "tcp4":
		host, _, err := net.SplitHostPort(addr)
		if err != nil || host != "127.0.0.1" {
			return nil, errors.New(outside)
		}
	case "unix":
		if !filepath.IsAbs(addr) {
			return nil, errors.New(outside)
		}
	default:
		return nil, errors.New(outside)
	}
	d := net.Dialer{Timeout: time.Second}
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	c.SetWriteDeadline(time.Now().Add(time.Second))
	if err = json.NewEncoder(c).Encode(envelope{token, req}); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
