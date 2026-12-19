package acp

import (
	"context"
	"testing"
)

func TestHostReplyAndCancelInWireOrder(t *testing.T) {
	for _, answerFirst := range []bool{true, false} {
		var s server
		ctx, cancel := context.WithCancel(context.Background())
		ch := make(chan packet, 1)
		s.pending.Store("1", outboundReply{ch: ch, hostContext: ctx})
		// Deliver both frames on the reader before the worker resumes.
		if !answerFirst {
			cancel()
		}
		handler, _ := s.pending.LoadAndDelete("1")
		handler.(outboundReply).deliver(packet{Result: []byte(`{"content":"done"}`)})
		cancel()
		reply, ok := s.awaitHostReply(ctx, "1", 1, ch)
		if ok != answerFirst || ok && string(reply.Result) != `{"content":"done"}` {
			t.Fatalf("answer first %v: accepted %v, reply %s", answerFirst, ok, reply.Result)
		}
	}
}
