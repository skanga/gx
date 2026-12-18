//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestCatalogInputWatch(t *testing.T) {
	const cancel = `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":7}}`
	const list = `{"jsonrpc":"2.0","id":8,"method":"session/list","params":{}}`
	for _, tc := range []struct {
		name, frames   string
		eof, interrupt bool
	}{
		{"matching", cancel + "\n" + list + "\n", false, true},
		{"eof", list + "\n", true, true},
		{"fragmented", strings.Repeat(" ", 17000) + list + "\n" + cancel + "\n", false, true},
		{"wrong type", strings.Replace(cancel, "7", `"7"`, 1) + "\n", false, false},
		{"request with ID", strings.Replace(cancel, `"method"`, `"id":2,"method"`, 1) + "\n", false, false},
		{"idle", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			defer w.Close()
			input := catalogInput{file: r, reader: bufio.NewReaderSize(r, 128)}
			ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			written := make(chan error, 1)
			go func() {
				_, err := io.WriteString(w, tc.frames)
				if tc.eof {
					w.Close()
				}
				written <- err
			}()
			interrupted := input.watch(ctx, packet{ID: json.RawMessage("7"), Method: "session/new"}, func(wait context.Context) {
				if tc.interrupt {
					<-wait.Done()
					return
				}
				select {
				case <-wait.Done():
					t.Error("unrelated input cancelled catalog")
				case <-time.After(20 * time.Millisecond):
				}
			})
			if ctx.Err() != nil || interrupted != tc.interrupt {
				t.Fatalf("watch cancelled=%v, timeout=%v", interrupted, ctx.Err())
			}
			if err := <-written; err != nil {
				t.Fatal(err)
			}
			if !tc.eof {
				w.Close()
			}
			got, err := io.ReadAll(input.reader)
			if err != nil || string(got) != tc.frames {
				t.Fatalf("read back %d of %d bytes, error %v", len(got), len(tc.frames), err)
			}
		})
	}
}

func TestCancelNewSessionDuringCatalogRequest(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	in, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer writer.Close()
	started := make(chan struct{}, 1)
	client := &provider.Client{Protocol: "codex", APIKey: "fixture", Model: "test", HTTP: &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}}
	opts := Options{Storage: storage, Authenticate: func(context.Context) error { return nil }, NewProvider: func(string) *provider.Client { return client },
		Open: func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
			w, err := workspace.Open(cwd, "")
			if err != nil {
				return nil, err
			}
			saved, err := session.Open(storage, cwd, false)
			if err != nil {
				return nil, err
			}
			return &agent.Agent{Provider: client, Workspace: w, Session: saved}, nil
		}}
	out, replyWriter := io.Pipe()
	defer out.Close()
	timer := time.AfterFunc(5*time.Second, func() { out.CloseWithError(context.DeadlineExceeded) })
	defer timer.Stop()
	dec := json.NewDecoder(out)
	ended := make(chan error, 1)
	go func() {
		defer replyWriter.Close()
		ended <- Serve(context.Background(), in, replyWriter, opts)
	}()
	send := json.NewEncoder(writer)
	send.Encode(object{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": object{"protocolVersion": 1}})
	var init object
	if err := dec.Decode(&init); err != nil || init["result"] == nil {
		t.Fatalf("initialize: %v %v", init, err)
	}
	send.Encode(object{"jsonrpc": "2.0", "id": "new", "method": "session/new", "params": object{"cwd": root}})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("catalog request did not start")
	}
	send.Encode(object{"jsonrpc": "2.0", "id": 3, "method": "session/list", "params": object{"cwd": root}})
	send.Encode(object{"jsonrpc": "2.0", "method": "$/cancel_request", "params": object{"requestId": "new"}})
	// Keep the pipe open until the server has replied, to distinguish cancellation from EOF.
	var reply struct {
		ID     any
		Error  *rpcError
		Result json.RawMessage
	}
	for _, id := range []any{"new", float64(3)} {
		reply.Error = nil
		if err := dec.Decode(&reply); err != nil || reply.ID != id {
			t.Fatalf("want %v, got %+v, %v", id, reply, err)
		}
		if id == "new" {
			if reply.Error == nil || reply.Error.Code != -32800 {
				t.Fatalf("expected cancellation, got %+v", reply)
			}
		} else if reply.Error != nil {
			t.Fatal(reply.Error)
		}
	}
	writer.Close()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
