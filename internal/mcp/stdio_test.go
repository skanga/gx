package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStdioOverlappingCalls(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	server.SetDeadline(time.Now().Add(5 * time.Second))
	c := newStdioClient(client)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.readStdio(bufio.NewScanner(client))
	}()
	decoder := json.NewDecoder(server)
	type request struct {
		ID     int
		Params struct{ Name string }
	}
	for _, disconnect := range []bool{false, true} {
		results := make(chan error, 2)
		for _, name := range []string{"alpha", "beta"} {
			go func() {
				reply, err := c.call("tools/call", map[string]any{"name": name})
				if err == nil && string(reply["name"]) != fmt.Sprintf("%q", name) {
					err = fmt.Errorf("%s received %s", name, reply["name"])
				}
				results <- err
			}()
		}
		var calls [2]request
		for i := range calls {
			if err := decoder.Decode(&calls[i]); err != nil {
				t.Fatal(err)
			}
		}
		if calls[0].ID == calls[1].ID {
			t.Fatal("duplicate request ID")
		}
		if disconnect {
			server.Close()
		} else {
			for _, i := range []int{1, 1, 0} {
				req := calls[i]
				if _, err := fmt.Fprintf(server, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"name\":%q}}\n", req.ID, req.Params.Name); err != nil {
					t.Fatal(err)
				}
			}
		}
		for range calls {
			select {
			case err := <-results:
				if disconnect {
					if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "The tool may have run") {
						t.Fatal(err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("missing call result")
			}
		}
	}
	<-done
	if _, err := c.call("tools/call", map[string]any{}); err != io.ErrUnexpectedEOF {
		t.Fatalf("call after disconnect: %v", err)
	}
}

func TestPrivateStdioCancelByRequestID(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	script, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	storage, cwd := t.TempDir(), t.TempDir()
	wire := filepath.Join(storage, "wire")
	cfg, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"fixture": map[string]any{"command": python, "args": []string{script}, "shared": false, "env": map[string]string{"MODE": "overlapping-calls", "WIRE": wire, "EXPECTED_DIR": cwd}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(storage, "mcp.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	var r Runtime
	defer r.Close()
	if _, err = r.Refresh(ctx, storage, cwd); err != nil {
		t.Fatal(err)
	}
	const alias = "mcp_fixture_echo"
	if err = r.ResolveCommandTool(alias); err != nil {
		t.Fatal(err)
	}
	if r.connections["fixture"].writeDeadline == nil {
		t.Skip("this platform does not support pipe write deadlines")
	}
	run := func(ctx context.Context, tag string) <-chan error {
		finished := make(chan error, 1)
		go func() {
			result, err := r.RunCommand(ctx, alias, fmt.Sprintf(`{"tag":%q}`, tag), "", nil)
			if err == nil && result != tag+"\n" {
				err = fmt.Errorf("expected %s, got %q", tag, result)
			}
			finished <- err
		}()
		return finished
	}
	firstCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	first := run(firstCtx, "first")
	// Wait until each call is on the wire before allowing cancellation.
	waitForStart := func(tag string) {
		t.Helper()
		for {
			if _, err := os.Stat(wire + "." + tag); err == nil {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
	}
	waitForStart("first")
	second := run(ctx, "second")
	waitForStart("second")
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted call: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if err := <-run(ctx, "malformed"); err == nil || !strings.Contains(err.Error(), "invalid reply") {
		t.Fatalf("truncated reply: %v", err)
	}
	if err := <-run(ctx, "later"); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(wire)
	if err != nil || strings.Count(string(log), "server/discover\n") != 1 || strings.Count(string(log), "notifications/cancelled\n") != 1 {
		t.Fatalf("unexpected wire log %q (%v)", log, err)
	}
}

func TestInterruptedStdioFrame(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	c := newStdioClient(client)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.sendStdioContext(ctx, map[string]any{"data": "unfinished frame"}) }()
	server.SetReadDeadline(time.Now().Add(time.Second))
	var prefix [1]byte
	if _, err := io.ReadFull(server, prefix[:]); err != nil {
		t.Fatal(err)
	}
	waitCtx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	if err := c.sendStdioContext(waitCtx, map[string]any{"data": "queued frame"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued writer: %v", err)
	}
	if c.dead.Load() {
		t.Fatal("queued cancellation closed the stream")
	}
	cancel()
	if err := <-done; !errors.Is(err, io.ErrShortWrite) || !c.dead.Load() {
		t.Fatalf("partial write: %v, dead %v", err, c.dead.Load())
	}
}

func TestServerMessageBoundary(t *testing.T) {
	const limit = 5000
	for _, ending := range []string{"", "\n", "\r\n"} {
		for _, n := range []int{limit - 1, limit, limit + 1} {
			scan := messageScanner(strings.NewReader(strings.Repeat("s", n)+ending), limit)
			if n <= limit {
				if !scan.Scan() || len(scan.Bytes()) != n || scan.Scan() || scan.Err() != nil {
					t.Fatalf("size %d ending %q: %v", n, ending, scan.Err())
				}
			} else if scan.Scan() || !errors.Is(scan.Err(), errMessageTooLarge) {
				t.Fatalf("accepted overflow ending %q: %v", ending, scan.Err())
			}
		}
	}
}

func TestStdioRefusedLineIsolatedByRequest(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	server.SetDeadline(time.Now().Add(5 * time.Second))
	c := newStdioClient(client)
	c.refusedGrace = 150 * time.Millisecond
	go c.readStdio(bufio.NewScanner(client))
	decoder := json.NewDecoder(server)
	start := func(method string) (int, <-chan error) {
		t.Helper()
		out := make(chan error, 1)
		go func() {
			_, err := c.call(method, map[string]any{})
			out <- err
		}()
		var req struct{ ID int }
		if err := decoder.Decode(&req); err != nil {
			t.Fatal(err)
		}
		return req.ID, out
	}
	line := func(format string, args ...any) {
		t.Helper()
		if _, err := fmt.Fprintf(server, format+"\n", args...); err != nil {
			t.Fatal(err)
		}
	}
	progress := func(id int, n int) {
		line(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":%d,"progress":%d}}`, id, n)
	}
	silent, stalled := start("tools/call")
	active, working := start("tools/call")
	progress(silent, 5)
	line("unreadable")
	progress(silent, 5)
	progress(active, 1)
	later, fresh := start("tools/call")
	var cancel struct {
		Method string
		Params struct{ RequestID int }
	}
	if err := decoder.Decode(&cancel); err != nil || cancel.Method != "notifications/cancelled" || cancel.Params.RequestID != silent {
		t.Fatalf("cancel = %+v, %v", cancel, err)
	}
	if err := <-stalled; !errors.Is(err, malformedRound) {
		t.Fatal(err)
	}
	line(`{"jsonrpc":"2.0","id":%d,"result":{}}`, active)
	if err := <-working; err != nil {
		t.Fatal(err)
	}
	line(`{"jsonrpc":"2.0","id":"%d","result":{}}`, later)
	if err := <-fresh; err != nil {
		t.Fatal(err)
	}

	broken, failed := start("tools/call")
	line(`{"id":%d,"result":`, broken)
	var protocol *responseError
	if err := <-failed; !errors.As(err, &protocol) || protocol.Code != -32600 {
		t.Fatal(err)
	}
	// A malformed line seen alongside a call cannot be attributed to the list.
	// Repeat with just the list outstanding to verify both outcomes.
	for _, overlapping := range []bool{true, false} {
		listID, listed := start("tools/list")
		if overlapping {
			other, answered := start("tools/call")
			line("unreadable")
			line(`{"jsonrpc":"2.0","id":%d,"result":{}}`, other)
			if err := <-answered; err != nil {
				t.Fatal(err)
			}
		} else {
			line("unreadable")
		}
		if err := decoder.Decode(&cancel); err != nil || cancel.Params.RequestID != listID {
			t.Fatalf("cancel %+v, %v", cancel, err)
		}
		want := error(malformedRound)
		if overlapping {
			want = errListUnanswered
		}
		if err := <-listed; !errors.Is(err, want) {
			t.Fatalf("overlap %t: %v", overlapping, err)
		}
	}

}

func TestRefusedStdioResponseID(t *testing.T) {
	for frame, want := range map[string]string{
		`{"id":7,"result":`:        "7",
		`{"id":"7","result":42}`:   "7",
		`{"id":7,"id":`:            "",
		`{"id":7,"params":`:        "",
		`{"id":7,"method":"ping"}`: "",
		`{"result":{"id":7}`:       "",
	} {
		if got := refusedResponseID([]byte(frame)); got != want {
			t.Errorf("%s: got %q, want %q", frame, got, want)
		}
	}
}

func TestStdioDiscoveryFallback(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		legacy       bool
	}{
		{"empty", `"result":{}`, true},
		{"silent", "", true},
		{"unknown method", `"error":{"code":-32600,"message":"unsupported request"}`, true},
		{"invalid list", `"result":{"resultType":"complete","supportedVersions":null}`, true},
		{"legacy version", `"result":{"resultType":"complete","supportedVersions":["2025-03-26"]}`, true},
		{"explicit rejection", `"error":{"code":-32021,"message":"missing capability"}`, false},
		{"no shared version", `"result":{"resultType":"complete","supportedVersions":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			server.SetDeadline(time.Now().Add(15 * time.Second))
			c := newStdioClient(client)
			go c.readStdio(bufio.NewScanner(client))
			done := make(chan error, 1)
			go func() {
				v, tools, err := c.discover()
				if err == nil && (v != "2025-03-26" || !tools) {
					err = fmt.Errorf("version %q tools %v", v, tools)
				}
				done <- err
			}()
			decoder := json.NewDecoder(server)
			read := func(method string) int {
				t.Helper()
				var req struct {
					Method string
					ID     int
					Params struct{ ProtocolVersion string }
				}
				if err := decoder.Decode(&req); err != nil || req.Method != method {
					t.Fatalf("expected %s, got %+v (%v)", method, req, err)
				}
				if method == "initialize" && req.Params.ProtocolVersion != "2025-11-25" {
					t.Errorf("initial version %q", req.Params.ProtocolVersion)
				}
				return req.ID
			}
			probe := read("server/discover")
			if tc.answer != "" {
				fmt.Fprintf(server, "{\"jsonrpc\":\"2.0\",\"id\":%d,%s}\n", probe, tc.answer)
			}
			if tc.legacy {
				id := read("initialize")
				if tc.answer == "" {
					// A delayed discovery response must not satisfy initialize.
					fmt.Fprintf(server, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{}}\n", probe)
				}
				fmt.Fprintf(server, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"protocolVersion\":\"2025-03-26\",\"capabilities\":{\"tools\":{}}}}\n", id)
				read("notifications/initialized")
			}
			select {
			case err := <-done:
				if (err == nil) != tc.legacy {
					t.Fatalf("discovery error %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("discovery stalled")
			}
		})
	}
}
