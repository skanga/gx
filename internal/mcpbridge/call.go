package mcpbridge

import (
	"context"
	"encoding/binary"
	"io"
	"time"
)

// The command sends its arguments only after the shell that owns its bridge
// is being followed. A client that exited while detached cannot start a call.
const MaxArguments = 1 << 20
const maxResult = 16 << 20

func (r Request) Execute(ctx context.Context, execute func(context.Context, string, string) Reply) {
	defer r.reply.Close()
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.reply.SetDeadline(time.Now().Add(5 * time.Second))
	stop := context.AfterFunc(ctx, func() { r.reply.Close() })
	defer stop()
	if _, err := r.reply.Write([]byte{'G'}); err != nil {
		return
	}
	var size uint32
	if err := binary.Read(r.reply, binary.BigEndian, &size); err != nil || size > MaxArguments {
		return
	}
	args := make([]byte, size)
	if _, err := io.ReadFull(r.reply, args); err != nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	r.reply.SetDeadline(time.Time{})
	go func() { var b [1]byte; r.reply.Read(b[:]); cancel() }()
	response := execute(callCtx, r.Target, string(args))
	if len(response.Text) > maxResult {
		response = Reply{Code: 1, Text: "MCP command result exceeds 16 MiB"}
	}
	if callCtx.Err() != nil {
		return
	}
	r.reply.SetWriteDeadline(time.Now().Add(10 * time.Second))
	header := [5]byte{byte(response.Code)}
	binary.BigEndian.PutUint32(header[1:], uint32(len(response.Text)))
	if _, err := r.reply.Write(header[:]); err == nil {
		io.WriteString(r.reply, response.Text)
	}
}

func Call(ctx context.Context, target, args string) Reply {
	if len(args) > MaxArguments {
		return Reply{Code: 2, Text: "the arguments exceed 1 MiB"}
	}
	c, err := dial(ctx, Request{Verb: "call", Target: target})
	if err != nil {
		return Reply{Code: 3, Text: outside}
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	c.SetDeadline(time.Now().Add(2 * time.Minute))
	var ack [1]byte
	if _, err = io.ReadFull(c, ack[:]); err != nil || ack[0] != 'G' {
		return Reply{Code: 3, Text: "No active gx shell call to reach. Use shell interact to follow the command."}
	}
	lost := Reply{Code: 1, Text: "The connection to gx was lost. The call may have run; check its effect before running it again."}
	if err = binary.Write(c, binary.BigEndian, uint32(len(args))); err != nil {
		return lost
	}
	if _, err = io.WriteString(c, args); err != nil {
		return lost
	}
	c.SetDeadline(time.Time{})
	var header [5]byte
	if _, err = io.ReadFull(c, header[:]); err != nil {
		return lost
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size > maxResult || header[0] > 6 {
		return Reply{Code: 1, Text: "invalid MCP command response"}
	}
	data := make([]byte, size)
	if _, err = io.ReadFull(c, data); err != nil {
		return lost
	}
	return Reply{Code: int(header[0]), Text: string(data)}
}
