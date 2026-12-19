// Package mcpbridge connects an agent's shell command to its active MCP catalog.
package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os/exec"
	"time"
)

const Env = "GX_MCP_LOOKUP_V1"

// Detached jobs can hold 64 accepted requests before clients wait in the transport.
const pendingRequests = 64
const maxRequest = 32 << 10
const outside = "no running gx shell call to reach. It works only in a command that gx's shell tool runs, until that command ends."

type Reply struct {
	Text string
	Code int
}

type channel interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

type Request struct {
	Verb, Target string
	reply        channel
}

func (r Request) Respond(text string, err error) {
	defer r.reply.Close()
	response := Reply{Text: text}
	if err != nil {
		response = Reply{Text: err.Error(), Code: 1}
	}
	r.reply.SetWriteDeadline(time.Now().Add(2 * time.Second))
	json.NewEncoder(r.reply).Encode(response)
}

type Bridge struct {
	Requests <-chan Request
	attach   func(*exec.Cmd)
	close    func()
}

// The listener has stopped sending before shutdown releases unclaimed sockets.
func discardPending(requests chan Request) {
	for {
		select {
		case r := <-requests:
			r.reply.Close()
		default:
			return
		}
	}
}

func (b *Bridge) Attach(cmd *exec.Cmd) {
	if b != nil {
		b.attach(cmd)
	}
}
func (b *Bridge) Close() {
	if b != nil {
		b.close()
	}
}

func Query(ctx context.Context, verb, target string) Reply {
	conn, err := dial(ctx, Request{Verb: verb, Target: target})
	if err != nil {
		return Reply{Text: outside, Code: 3}
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Minute))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var reply Reply
	err = json.NewDecoder(io.LimitReader(conn, 2<<20)).Decode(&reply)
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return Reply{Text: "Use shell interact to follow the command while it waits for gx mcp call.", Code: 3}
		}
		return Reply{Text: outside, Code: 3}
	}
	return reply
}
