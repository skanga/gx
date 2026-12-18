package provider

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gx/internal/debugtrace"
)

func TestGatewayStaleConnectionEvidence(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		g    gatewayConnection
		err  error
		want bool
	}{
		{gatewayConnection{opens: 1, reused: true}, syscall.ECONNRESET, true},
		{gatewayConnection{opens: 1, reused: true}, syscall.ENOTCONN, true},
		{gatewayConnection{opens: 1, reused: true, sent: now.Add(-5 * time.Second)}, io.EOF, true},
		{gatewayConnection{opens: 1, reused: true, sent: now.Add(-5001 * time.Millisecond)}, syscall.ECONNRESET, false},
		{gatewayConnection{opens: 1, reused: true, sent: now}, io.ErrUnexpectedEOF, false},
		{gatewayConnection{opens: 1, reused: true, sent: now, received: true}, syscall.ECONNRESET, false},
		{gatewayConnection{opens: 1, sent: now}, io.EOF, false},
		{gatewayConnection{opens: 2, reused: true, sent: now}, io.EOF, false},
		{gatewayConnection{opens: 1, reused: true}, errors.Join(context.Canceled, syscall.ECONNRESET), false},
	} {
		if tc.g.stale(tc.err, now) != tc.want {
			t.Fatal(tc)
		}
	}
}

func TestGatewayClosedPooledConnection(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {
			var dials atomic.Int32
			tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				client, peer := net.Pipe()
				first := dials.Add(1) == 1
				go func() {
					defer peer.Close()
					reader := bufio.NewReader(peer)
					for i := 0; ; i++ {
						req, err := http.ReadRequest(reader)
						if err != nil {
							return
						}
						data, err := io.ReadAll(req.Body)
						req.Body.Close()
						if err != nil || string(data) != "fixture" {
							t.Errorf("body %s %v", data, err)
							return
						}
						if first && i == 1 {
							if partial {
								io.WriteString(peer, "HTTP/1.1 200 OK\r\nX-Partial: ")
							}
							return
						}
						io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
					}
				}()
				return client, nil
			}}
			defer tr.CloseIdleConnections()
			var log strings.Builder
			ctx, stop := context.WithTimeout(debugtrace.WithContext(context.Background(), debugtrace.Trace{Out: &log}), 3*time.Second)
			defer stop()
			c := Client{Protocol: "gateway", HTTP: &http.Client{Transport: tr}}
			send := func() error {
				req, _ := http.NewRequestWithContext(ctx, "POST", "http://fake.invalid/model", strings.NewReader("fixture"))
				resp, err := c.sendGateway(req, nil)
				if err != nil {
					return err
				}
				defer resp.Body.Close()
				_, err = io.Copy(io.Discard, resp.Body)
				return err
			}
			if err := send(); err != nil {
				t.Fatal(err)
			}
			err := send()
			if partial {
				if err == nil || dials.Load() != 1 || strings.Contains(log.String(), "stale_connection_retry") {
					t.Fatal(err, log.String())
				}
			} else if err != nil || dials.Load() != 2 || strings.Count(log.String(), "event=stale_connection_retry") != 1 || !strings.Contains(log.String(), "attempt=2") {
				t.Fatal(err, log.String())
			}
		})
	}
}

func TestGatewayCompletionTraceAfterRetry(t *testing.T) {
	var log strings.Builder
	ctx := debugtrace.WithContext(context.Background(), debugtrace.Trace{Out: &log})
	wire := events(`{"type":"text-delta","delta":"é"}`, `{"type":"finish","finishReason":{"unified":"stop"}}`)
	row := &modelTrace{gatewayAttempt: 2}
	row.call.TurnID, row.call.StepID = 5, 6
	body := &tracedBody{io.NopCloser(strings.NewReader(wire)), row}
	_, err := readGatewaySearchReply(ctx, body, nil, "fixture", "", "")
	if err != nil || !strings.Contains(log.String(), "event=stream_complete turn_id=5 step_id=6 attempt=2 finish_reason=stop content_bytes=2 tool_call_count=0 tool_calls=0") {
		t.Fatal(err, log.String())
	}
}
