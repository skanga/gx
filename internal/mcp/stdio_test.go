package mcp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestStdioOverlappingCalls(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	server.SetDeadline(time.Now().Add(5 * time.Second))
	c := &rpcClient{in: client, pending: make(map[string]chan wireReply)}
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
