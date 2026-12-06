package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSubscriptionRefreshPublishesOnlyCompleteCatalog(t *testing.T) {
	storage, cwd := t.TempDir(), t.TempDir()
	const config = `{"mcpServers":{"remote":{"type":"http","url":"http://localhost/mcp"}}}`
	if err := os.WriteFile(filepath.Join(storage, "mcp.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	type stream struct {
		id int
		w  *io.PipeWriter
	}
	opened := make(chan stream, 1)
	var phase string
	var reject int
	var calls []string
	lists := 0
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var msg struct {
			ID     int
			Method string
			Params map[string]any
		}
		if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
			return nil, err
		}
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}}
		var result any
		switch msg.Method {
		case "server/discover":
			result = map[string]any{"resultType": "complete", "supportedVersions": []string{modernVersion}, "capabilities": map[string]any{"tools": map[string]bool{"listChanged": true}}}
		case "subscriptions/listen":
			r, w := io.Pipe()
			resp.Body = r
			resp.Header.Set("Content-Type", "text/event-stream")
			context.AfterFunc(req.Context(), func() { r.Close() })
			opened <- stream{msg.ID, w}
			return resp, nil
		case "tools/list":
			lists++
			name := "old"
			if phase != "" {
				name = "fresh"
			}
			schema := map[string]any{"type": "object"}
			if phase == "changed-schema" {
				schema["properties"] = map[string]any{"n": map[string]string{"type": "integer"}}
			}
			page := map[string]any{"resultType": "complete", "tools": []any{map[string]any{"name": name, "inputSchema": schema}}, "ttlMs": 60000}
			if phase == "unavailable" {
				if msg.Params["cursor"] == nil {
					page["nextCursor"] = "p2"
				} else {
					resp.StatusCode = 503
					resp.Body = io.NopCloser(strings.NewReader(""))
					return resp, nil
				}
			}
			result = page
		case "tools/call":
			calls = append(calls, msg.Params["name"].(string))
			if reject != 0 {
				resp.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":%d,"message":"failed"}}`, msg.ID, reject)))
				return resp, nil
			}
			result = map[string]any{"content": []any{}}
		default:
			return nil, fmt.Errorf("unexpected method %s", msg.Method)
		}
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
		resp.Body = io.NopCloser(strings.NewReader(string(body)))
		return resp, err
	})
	var r Runtime
	_, err := r.Refresh(context.Background(), storage, cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	list := func(want string) {
		t.Helper()
		result, err := r.Search("", "remote")
		matches := result.Matches
		if err != nil || len(matches) != 1 || matches[0].wireName != want {
			t.Fatalf("wanted %s, got %v (%v)", want, matches, err)
		}
	}
	list("old")
	var listen stream
	select {
	case listen = <-opened:
	case <-time.After(time.Second):
		t.Fatal("listen did not start")
	}
	defer listen.w.Close()
	notice := func(method string, id int, filter string) {
		t.Helper()
		_, err := fmt.Fprintf(listen.w, "data: {\"jsonrpc\":\"2.0\",\"method\":%q,\"params\":{\"_meta\":{\"io.modelcontextprotocol/subscriptionId\":%d}%s}}\r\r", method, id, filter)
		if err != nil {
			t.Fatal(err)
		}
	}
	notice("notifications/subscriptions/acknowledged", listen.id, `,"notifications":{"toolsListChanged":true}`)
	notice("notifications/tools/list_changed", listen.id+1, "")
	for i := 0; i < 10; i++ {
		notice("notifications/tools/list_changed", listen.id, "")
	}
	// The reader starts the next event only after dispatching the previous one.
	if _, err := io.WriteString(listen.w, ": barrier\n\n"); err != nil {
		t.Fatal(err)
	}
	if got := r.connections["remote"].generation.Load(); got != 10 {
		t.Fatalf("processed %d valid changes", got)
	}
	phase = "unavailable"
	list("old")
	if lists != 3 {
		t.Fatalf("expected one two-page refresh after initial listing, got %d pages", lists)
	}
	if _, err := r.Run(context.Background(), "mcp_remote_old", "{}"); err != nil {
		t.Fatal(err)
	}
	phase = "ready"
	if _, err := r.Run(context.Background(), "mcp_remote_old", "{}"); err == nil || !strings.Contains(err.Error(), "no longer available") {
		t.Fatalf("old call: %v", err)
	}
	list("fresh")
	if _, err := r.Run(context.Background(), "mcp_remote_fresh", "{}"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(calls) != "[old fresh]" || lists != 6 {
		t.Fatalf("calls %v and list pages %d", calls, lists)
	}
	for _, code := range []int{-32603, -32601, -32602} {
		reject = code
		beforeLists, beforeCalls := lists, len(calls)
		if _, err := r.Run(context.Background(), "mcp_remote_fresh", "{}"); err == nil {
			t.Fatal("expected JSON-RPC failure")
		}
		list("fresh")
		wantLists := beforeLists
		if code != -32603 {
			wantLists++
		}
		if lists != wantLists || len(calls) != beforeCalls+1 {
			t.Errorf("code %d: lists %d, calls %v", code, lists, calls)
		}
	}
	reject = 0
	args, schema, prepErr := r.PrepareArguments("mcp_remote_fresh", `{"n":"40"}`)
	if prepErr != nil {
		t.Fatal(prepErr)
	}
	phase = "changed-schema"
	notice("notifications/tools/list_changed", listen.id, "")
	if _, err := io.WriteString(listen.w, ": barrier\n\n"); err != nil {
		t.Fatal(err)
	}
	before := len(calls)
	if _, err := r.RunPrepared(context.Background(), "mcp_remote_fresh", args, schema); err == nil || !strings.Contains(err.Error(), "changed after review") || len(calls) != before {
		t.Fatalf("changed definition: calls %v, err %v", calls, err)
	}
	args, schema, prepErr = r.PrepareArguments("mcp_remote_fresh", `{"n":"40"}`)
	if prepErr != nil {
		t.Fatal(prepErr)
	}
	if args != `{"n":40}` {
		t.Fatalf("review arguments: %s", args)
	}
	if _, err := r.RunPrepared(context.Background(), "mcp_remote_fresh", args, schema); err != nil {
		t.Fatal(err)
	}

}

func TestSubscriptionAcknowledgement(t *testing.T) {
	for _, filter := range []string{`{}`, `{"resourcesListChanged":true}`, `{"toolsListChanged":true,"other":true}`} {
		var c rpcClient
		c.notices.start(7)
		msg, err := object([]byte(`{"jsonrpc":"2.0","method":"notifications/subscriptions/acknowledged","params":{"_meta":{"io.modelcontextprotocol/subscriptionId":7},"notifications":` + filter + `}}`))
		if err != nil {
			t.Fatal(err)
		}
		if !c.observe(msg) || c.notices.id != "" {
			t.Fatalf("accepted partial or unexpected filter %s", filter)
		}
	}
}

func TestCatalogExpiryAcrossPages(t *testing.T) {
	for _, tc := range []struct {
		first           string
		legacy, expired bool
	}{
		{"0", false, true}, {"-1", false, true}, {"null", false, true}, {"1", false, true}, {"60000", false, false}, {"0", true, false},
	} {
		c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
		c.modern = !tc.legacy
		pages := 0
		c.http.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var msg struct {
				ID     int
				Params map[string]json.RawMessage
			}
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
				return nil, err
			}
			pages++
			page := `"ttlMs":60000`
			if pages == 1 {
				page = `"ttlMs":` + tc.first + `,"nextCursor":""`
			} else {
				if string(msg.Params["cursor"]) != `""` {
					t.Errorf("missing empty cursor")
				}
				if tc.first == "1" {
					time.Sleep(5 * time.Millisecond)
				}
			}
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"resultType":"complete","tools":[],%s}}`, msg.ID, page)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		err := c.list(&Server{})
		c.close()
		expired := !c.expires.IsZero() && !time.Now().Before(c.expires)
		if err != nil || pages != 2 || expired != tc.expired {
			t.Errorf("ttl %s legacy %t: pages %d, expired %t, err %v", tc.first, tc.legacy, pages, expired, err)
		}
	}
}

func TestHTTPSubscriptionReconnectAndServerCancel(t *testing.T) {
	c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
	c.modern = true
	defer c.close()
	type listen struct {
		id     int
		writer *io.PipeWriter
		done   <-chan struct{}
	}
	listens := make(chan listen, 4)
	var current int
	c.http.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var msg struct {
			ID     int
			Method string
		}
		if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
			return nil, err
		}
		header := http.Header{"Content-Type": {"text/event-stream"}}
		if msg.Method == "subscriptions/listen" {
			reader, writer := io.Pipe()
			context.AfterFunc(req.Context(), func() { reader.Close() })
			listens <- listen{msg.ID, writer, req.Context().Done()}
			return &http.Response{StatusCode: 200, Header: header, Body: reader}, nil
		}
		// The server sends a cancel for this tool (ignored), then ends the
		// subscription on the same stream, before answering the tool.
		data := fmt.Sprintf("data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/cancelled\",\"params\":{\"requestId\":%d}}\n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/cancelled\",\"params\":{\"requestId\":%d}}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[]}}\n\n", msg.ID, current, msg.ID)
		return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	next := func() listen {
		t.Helper()
		select {
		case l := <-listens:
			return l
		case <-time.After(4 * time.Second):
			t.Fatal("missing listen")
			return listen{}
		}
	}
	c.http.listen(c.listenRequest(), c.rpcClient)
	first := next()
	dropped := time.Now()
	first.writer.Close()
	second := next()
	defer second.writer.Close()
	if second.id == first.id || time.Since(dropped) < time.Second {
		t.Fatal("reconnect reused ID or skipped backoff")
	}
	current = second.id
	for _, n := range []struct {
		method string
		id     int
		filter string
	}{
		{"subscriptions/acknowledged", second.id, `,"notifications":{"toolsListChanged":true}`},
		{"tools/list_changed", first.id, ""},
		{"subscriptions/acknowledged", second.id, `,"notifications":{}`},
		{"tools/list_changed", second.id, ""},
	} {
		_, err := fmt.Fprintf(second.writer, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/%s\",\"params\":{\"_meta\":{\"io.modelcontextprotocol/subscriptionId\":%d}%s}}\n\n", n.method, n.id, n.filter)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(second.writer, ": barrier\n\n"); err != nil {
		t.Fatal(err)
	}
	if got := c.generation.Load(); got != 1 {
		t.Fatalf("got %d list changes", got)
	}
	result, err := c.callTool(context.Background(), Match{wireName: "echo"}, json.RawMessage("{}"), nil)
	if err != nil || string(result["content"]) != "[]" {
		t.Fatalf("tool result %v, %v", result, err)
	}
	select {
	case <-second.done:
	case <-time.After(time.Second):
		t.Fatal("server cancellation left the listener open")
	}
	// A clean end exits the worker while the connection is still live.
	exited := make(chan struct{})
	go func() { c.http.listener.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("server cancellation scheduled another listen")
	}
}
