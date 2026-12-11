package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestHTTPCallReleasesUnfinishedResponse(t *testing.T) {
	for _, stall := range []bool{false, true} {
		c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
		c.modern = true
		closed := make(chan struct{})
		c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			reader, writer := io.Pipe()
			// Like net/http, unblock a pending read when the request is cancelled.
			stop := context.AfterFunc(r.Context(), func() { reader.CloseWithError(context.Canceled) })
			go func() {
				defer close(closed)
				defer stop()
				defer writer.Close()
				_, _ = io.WriteString(writer, ": keepalive\r\n\r\n")
				if stall {
					<-r.Context().Done()
					return
				}
				_, _ = io.WriteString(writer, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\r\r")
				// A write after the final response waits until gx closes the stream.
				_, _ = io.WriteString(writer, strings.Repeat(" ", 8192))
			}()
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: reader}, nil
		})
		timeout := 2 * time.Second
		if stall {
			timeout = 50 * time.Millisecond
		}
		err := c.withTimeout(context.Background(), timeout, func() error { _, err := c.call("tools/list", map[string]any{}); return err })
		c.close()
		if stall && !errors.Is(err, context.DeadlineExceeded) || !stall && err != nil {
			t.Fatalf("stall %t: %v", stall, err)
		}
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Fatal("response body remained open")
		}
	}
}

func TestProjectedHeaders(t *testing.T) {
	schema := json.RawMessage(`{"properties":{"options":{"properties":{"region":{"type":"string","x-mcp-header":"Region"}}},"count":{"type":"integer","x-mcp-header":"Count"}}}`)
	fields, err := toolProjections(schema)
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{}
	if err := projectArguments(headers, fields, json.RawMessage(`{"options":{"region":" east "},"count":9007199254740993}`)); err != nil {
		t.Fatal(err)
	}
	if headers.Get("Mcp-Param-Region") != "=?base64?IGVhc3Qg?=" || headers.Get("Mcp-Param-Count") != "9007199254740993" {
		t.Fatal(headers)
	}
	for _, bad := range []string{`{"x-mcp-header":"Root"}`, `{"properties":{"x":{"type":"object","x-mcp-header":"X"}}}`, `{"allOf":[{"properties":{"x":{"type":"string","x-mcp-header":"X"}}}]}`} {
		if _, err := toolProjections(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestDiscoveryHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		legacy bool
		modern bool
	}{
		{404, `{"jsonrpc":"2.0","id":7,"error":{"code":-32601}}`, false, true},
		{404, "", true, false},
		{400, `{"error":401,"reason":"Unauthorized"}`, false, false},
		{400, `{"jsonrpc":"2.0","id":9,"error":{"code":-32004}}`, false, false},
		{400, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Missing Mcp-Session-Id header"}}`, true, false},
	} {
		err := discoveryFailure(tc.status, strings.NewReader(tc.body), 7)
		var rpc *responseError
		if (errors.As(err, &rpc) && rpc.Code == -32601) != tc.legacy || errors.Is(err, errModernWithoutDiscovery) != tc.modern {
			t.Errorf("%d %s: %v", tc.status, tc.body, err)
		}
	}
}

func TestCallResultEnvelope(t *testing.T) {
	m := Match{Server: "demo", Name: "mcp_demo_probe"}
	for _, tc := range []struct {
		raw, want string
		failed    bool
	}{
		{`{"content":[],"_meta":{"private":"internal"}}`, `{"content":[],"isError":false}`, false},
		{`{"resultType":"complete","content":[],"structuredContent":9007199254740993,"isError":true}`, `{"content":[],"structuredContent":9007199254740993,"isError":true}`, true},
		{`{"resultType":"task","content":[]}`, "", true},
		{`{"structuredContent":{}}`, "", true},
		{`{"content":null}`, "", true},
		{`{"content":[],"isError":"false"}`, "", true},
		{`{"content":[],"isError":null}`, "", true},
	} {
		result, err := object([]byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		got, err := formatCallResult(m, result, nil)
		want := tc.want
		if want != "" {
			want = `{"server":"demo","tool":"mcp_demo_probe","result":` + want + "}"
		}
		if (err != nil) != tc.failed || got != want {
			t.Errorf("%s: got %q, %v", tc.raw, got, err)
		}
	}
}

func TestStateOnlyRoundLimits(t *testing.T) {
	const token = `"<&\u0061  é\t\/"`
	for _, cancelEarly := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		c := openHTTP(ctx, &Server{endpoint: "http://localhost/mcp"})
		c.modern = true
		calls := 0
		c.http.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			calls++
			if strings.Contains(string(raw), `"requestState":`+token) != (calls > 1) || strings.Contains(string(raw), "inputResponses") {
				t.Fatalf("wrong continuation: %s", raw)
			}
			if cancelEarly {
				cancel()
			}
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"resultType":"input_required","requestState":%s}}`, calls, token)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		_, err := c.callTool(ctx, Match{wireName: "echo"}, json.RawMessage("{}"), nil)
		if cancelEarly && (!errors.Is(err, context.Canceled) || calls != 1) || !cancelEarly && (!errors.Is(err, tooManyRounds) || calls != 10) {
			t.Errorf("cancel %t: %d calls, %v", cancelEarly, calls, err)
		}
		c.close()
		cancel()
	}
}

func TestMalformedInputRound(t *testing.T) {
	for _, raw := range []string{`{}`, `{"requestState":{}}`, `{"inputRequests":{}}`, `{"inputRequests":[]}`,
		`{"inputRequests":{"x":{"method":"other"}}}`,
		`{"inputRequests":{"a":{"method":"roots/list"},"\u0061":{"method":"roots/list"}}}`} {
		result, err := object([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = inputRequests(result); !errors.Is(err, malformedRound) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestCancelHTTPToolCall(t *testing.T) {
	for _, modern := range []bool{false, true} {
		c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
		c.modern = modern
		c.http.session = "fixture"
		requests := make(chan int, 1)
		started := make(chan struct{})
		c.http.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var msg struct {
				Method string
				Params struct{ RequestID int }
			}
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
				return nil, err
			}
			if msg.Method == "notifications/cancelled" {
				if req.Header.Get("Mcp-Session-Id") != "fixture" {
					return nil, errors.New("missing session")
				}
				requests <- msg.Params.RequestID
				return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
			}
			if trace := httptrace.ContextClientTrace(req.Context()); trace != nil {
				trace.WroteRequest(httptrace.WroteRequestInfo{})
			}
			close(started)
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			result <- c.withContext(ctx, func() error {
				_, err := c.callTool(ctx, Match{wireName: "echo"}, json.RawMessage("{}"), nil)
				return err
			})
		}()
		select {
		case <-started:
		case <-time.After(time.Second):
			cancel()
			t.Fatal("call did not start")
		}
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		c.close()
		select {
		case id := <-requests:
			if modern || id != 1 {
				t.Fatalf("modern %v cancelled id %d", modern, id)
			}
		default:
			if !modern {
				t.Fatal("legacy cancellation missing")
			}
		}
	}
}

func TestCatalogCursorRestartKeepsLastGoodList(t *testing.T) {
	c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
	c.modern = true
	defer c.close()
	const token = `"<&\u0061\/"`
	var calls, code int
	var failFirst bool
	c.http.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var msg struct {
			ID     int
			Params map[string]json.RawMessage
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		calls++
		next := msg.Params["cursor"] != nil
		if next && string(msg.Params["cursor"]) != token {
			t.Errorf("cursor changed: %s", msg.Params["cursor"])
		}
		field := fmt.Sprintf(`"result":{"tools":[{"name":"page%d","inputSchema":{"type":"object"}}],"nextCursor":%s}`, calls, token)
		if code != 0 && (failFirst || next) {
			field = fmt.Sprintf(`"error":{"code":%d,"message":"error"}`, code)
		} else if next {
			field = `"result":{"tools":[]}`
		}
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, msg.ID, field)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	var snapshot Server
	if err := c.list(&snapshot); err != nil || calls != 2 {
		t.Fatalf("initial listing: %v (%d calls)", err, calls)
	}
	for _, tc := range []struct {
		code     int
		first    bool
		requests int
	}{
		{-32602, false, 4}, {-32602, false, 4}, {-32602, true, 1}, {-32603, false, 2},
	} {
		code, failFirst = tc.code, tc.first
		before := calls
		if err := c.list(&snapshot); err == nil || calls-before != tc.requests {
			t.Fatalf("code %d: %v (%d calls)", code, err, calls-before)
		}
		if len(snapshot.Tools) != 1 || snapshot.Tools[0].Name != "page1" {
			t.Fatalf("stale snapshot lost: %v", snapshot.Tools)
		}
	}
}

func TestLegacyHTTPQuestionLifecycle(t *testing.T) {
	for _, scenario := range []string{"server-cancel", "user-cancel", "reply-refused", "headless", "unsafe-url", "malformed-url"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			c := openHTTP(ctx, &Server{endpoint: "http://localhost/mcp"})
			defer c.close()
			c.version = "2025-11-25"
			c.http.version = c.version
			openQuestion := make(chan struct{})
			posted := make(chan map[string]json.RawMessage, 2)
			closedQuestion := make(chan struct{})
			reader, writer := io.Pipe()
			defer writer.Close()
			context.AfterFunc(ctx, func() { reader.CloseWithError(ctx.Err()) })
			c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var msg map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
					return nil, err
				}
				r.Body.Close()
				if msg["method"] == nil {
					posted <- msg
					code := 202
					if scenario == "reply-refused" {
						code = 409
					}
					return &http.Response{StatusCode: code, Body: http.NoBody}, nil
				}
				context.AfterFunc(r.Context(), func() { reader.CloseWithError(context.Canceled) })
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: reader}, nil
			})
			var confirm Confirmation
			if scenario != "headless" {
				confirm = func(questionCtx context.Context, _ string, _ Form) (FormAnswer, error) {
					close(openQuestion)
					if scenario == "server-cancel" {
						<-questionCtx.Done()
						close(closedQuestion)
						return FormAnswer{}, questionCtx.Err()
					}
					if scenario == "user-cancel" {
						return FormAnswer{Action: "cancel"}, nil
					}
					return FormAnswer{Action: "decline"}, nil
				}
			}
			done := make(chan error, 1)
			go func() {
				_, err := c.callTool(ctx, Match{Server: "test", wireName: "echo"}, json.RawMessage(`{}`), confirm)
				done <- err
			}()
			event := func(frame string) {
				t.Helper()
				if _, err := fmt.Fprintf(writer, "data: %s\n\n", frame); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "unsafe-url", "malformed-url":
				destination := "http://example.test/private"
				if scenario == "malformed-url" {
					destination = "https://[]/private"
				}
				event(fmt.Sprintf(`{"jsonrpc":"2.0","method":"elicitation/create","id":"q","params":{"message":"Open","mode":"url","elicitationId":"private","url":%q}}`, destination))
			default:
				event(`{"jsonrpc":"2.0","method":"elicitation/create","id":"q","params":{"message":"Choose","requestedSchema":{"type":"object","properties":{"a":{"type":"boolean"}}}}}`)
			}
			if scenario == "server-cancel" {
				select {
				case <-openQuestion:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				event(`{"jsonrpc":"2.0","method":"ping","id":17}`)
			}
			var reply map[string]json.RawMessage
			select {
			case reply = <-posted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var want error
			switch scenario {
			case "server-cancel":
				if string(reply["id"]) != "17" || string(reply["result"]) != "{}" {
					t.Fatalf("ping: %s", reply)
				}
				event(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"q"}}`)
				select {
				case <-closedQuestion:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			case "unsafe-url", "malformed-url":
				select {
				case <-openQuestion:
					t.Fatal("opened a refused question")
				default:
				}
				if string(reply["id"]) != `"q"` {
					t.Fatal("wrong question ID", reply)
				}
				if scenario == "unsafe-url" {
					if string(reply["result"]) != `{"action":"decline"}` || reply["error"] != nil {
						t.Fatalf("unsafe URL response: %s", reply)
					}
				} else {
					var failure responseError
					if json.Unmarshal(reply["error"], &failure) != nil || failure.Code != -32602 || reply["result"] != nil {
						t.Fatalf("malformed URL response: %s", reply)
					}
				}
			case "headless":
				var failure responseError
				if json.Unmarshal(reply["error"], &failure) != nil || failure.Code != -32601 {
					t.Fatalf("headless: %s", reply)
				}
			case "user-cancel":
				if string(reply["result"]) != `{"action":"cancel"}` {
					t.Fatalf("cancel: %s", reply)
				}
				want = ErrInputCancelled
			case "reply-refused":
				want = httpStatusError(409)
			}
			if scenario != "reply-refused" {
				event(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`)
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("call error %v, want %v", err, want)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if len(posted) != 0 {
				t.Fatal("unexpected extra reply")
			}
		})
	}
}

func TestLegacyHTTPURLRequired(t *testing.T) {
	const target = `{"mode":"url","message":"Authorize","url":"https://example.test/private","elicitationId":"id1"}`
	for _, tc := range []struct {
		name, version, entries string
		decisions              []string
		retry                  bool
	}{
		{"editor server completion", "2025-11-25", strings.Replace(target, "elicitationId", `elicitation\u0049d`, 1), []string{"accept"}, true},
		{"editor session expired", "2025-11-25", target, []string{"accept"}, false},
		{"editor interrupt", "2025-11-25", target, []string{"accept"}, false},
		{"editor decline", "2025-11-25", target, []string{"decline"}, false},
		{"editor repeated ID", "2025-11-25", target + "," + target, nil, false},
		{"editor form only", "2025-11-25", target, nil, false},
		{"confirmed", "2025-11-25", target, []string{"accept", "accept"}, true},
		{"cancel after opening", "2025-11-25", target, []string{"accept", "cancel"}, false},
		{"headless", "2025-11-25", target, nil, false},
		{"unsupported version", "2025-06-18", target, nil, false},
		{"invalid second URL", "2025-11-25", target + `,{"mode":"url","message":"Authorize","url":"file:///tmp/private","elicitationId":"id2"}`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			c := openHTTP(ctx, &Server{endpoint: "http://localhost/mcp"})
			defer c.close()
			if strings.HasPrefix(tc.name, "editor") {
				c.editorInput = EditorURL
			}
			if tc.name == "editor form only" {
				c.editorInput = EditorForm
			}
			c.version = tc.version
			c.http.version = tc.version
			if tc.name == "editor session expired" {
				c.http.session = "test-session"
			}
			calls, questions := 0, 0
			firstID := ""
			c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody}, nil
				}
				if r.Method == http.MethodGet {
					if tc.name == "editor session expired" {
						return &http.Response{StatusCode: 404, Header: http.Header{}, Body: http.NoBody}, nil
					}
					body := "data: " + `{"jsonrpc":"2.0","method":"notifications/elicitation/complete","params":{"elicitationId":"id1"}}` + "\n\n"
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				defer r.Body.Close()
				var request struct {
					ID     json.RawMessage
					Method string
					Params map[string]json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					return nil, err
				}
				if request.Method != "tools/call" || string(request.Params["arguments"]) != `{"x":1}` || request.Params["inputResponses"] != nil || request.Params["requestState"] != nil {
					t.Fatalf("unexpected request: %+v", request)
				}
				calls++
				payload := `"error":{"code":-32042,"message":"authorization","data":{"elicitations":[` + tc.entries + `]}}`
				if calls == 1 {
					firstID = string(request.ID)
				} else {
					if !tc.retry || calls != 2 || string(request.ID) == firstID {
						t.Fatalf("unexpected retry %d id %s", calls, request.ID)
					}
					payload = `"result":{"content":[]}`
				}
				body := `{"jsonrpc":"2.0","id":` + string(request.ID) + "," + payload + "}"
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			published := 0
			var ask Confirmation
			if tc.name != "headless" {
				ask = func(ctx context.Context, server string, f Form) (FormAnswer, error) {
					if questions >= len(tc.decisions) || server != "s" || (f.Browser != nil) != (questions == 0) || f.ConfirmBrowserCompletion != (questions == 1) {
						t.Fatalf("unexpected prompt %d %+v", questions, f)
					}
					answer := tc.decisions[questions]
					questions++
					if tc.name == "editor server completion" || tc.name == "editor session expired" {
						c.http.legacyListenOnce(ctx, c.rpcClient, "", func(string) {})
						if published != 0 {
							t.Fatal("completion preceded consent")
						}
					}
					if tc.name == "editor interrupt" {
						cancel()
					}
					return FormAnswer{Action: answer, OnComplete: func() { published++ }}, nil
				}
			}
			_, err := c.callTool(ctx, Match{Server: "s", wireName: "tool"}, json.RawMessage(`{"x":1}`), ask)
			var rpc *responseError
			switch {
			case tc.name == "editor interrupt":
				if !errors.Is(err, context.Canceled) || calls != 1 {
					t.Fatalf("interrupt: %v, %d calls", err, calls)
				}
			case tc.retry:
				if err != nil || calls != 2 {
					t.Fatalf("retry: %v, %d calls", err, calls)
				}
			default:
				if !errors.As(err, &rpc) || rpc.Code != -32042 {
					t.Fatalf("expected original failure, got %v", err)
				}
			}
			if (tc.name == "editor server completion" && published != 1) || (tc.name != "editor server completion" && published != 0) {
				t.Fatalf("published %d notices", published)
			}
			if questions != len(tc.decisions) {
				t.Fatalf("got %d prompts", questions)
			}
		})
	}
}

func TestLegacyHTTPListenerOnlyDeliversNotifications(t *testing.T) {
	c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
	defer c.close()
	w, release := c.completions.watch(3)
	defer release()
	frames := []string{
		`{"jsonrpc":"2.0","id":3,"error":{"code":-32042,"data":{"elicitations":[{"mode":"url","url":"https://example.test","message":"Choose","elicitationId":"pending"}]}}}`,
		`{"jsonrpc":"2.0","method":"notifications/elicitation/complete","params":{"elicitationId":"pending"}}`,
		`{"jsonrpc":"2.0","method":"notifications/tools/list_changed","id":10}`,
		`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`,
	}
	c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("Last-Event-ID") != "previous" {
			t.Fatalf("listen: %v", r)
		}
		var wire strings.Builder
		wire.WriteString("id: valid-id\n\n")
		for _, frame := range frames {
			fmt.Fprintf(&wire, "id: invalid\x00id\ndata: %s\n\n", frame)
		}
		wire.WriteString("id: incomplete\n")
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire.String()))}, nil
	})
	var last string
	lost := c.http.legacyListenOnce(context.Background(), c.rpcClient, "previous", func(id string) {
		if id != "" {
			last = id
		}
	})
	if !lost || last != "valid-id" || c.generation.Load() != 1 || w.ctx.Err() != nil || w.missing != nil {
		t.Fatalf("lost=%t cursor=%q generation=%d waiter=%v", lost, last, c.generation.Load(), w)
	}
}

func TestLegacyHTTPListenRefusal(t *testing.T) {
	for _, tc := range []struct {
		status  int
		session string
		expired bool
	}{{405, "session", false}, {404, "", false}, {404, "session", true}, {401, "session", false}} {
		c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
		c.http.session = tc.session
		c.http.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Body: http.NoBody}, nil
		})
		if c.http.legacyListenOnce(context.Background(), c.rpcClient, "", nil) || c.http.expired.Load() != tc.expired {
			t.Errorf("refusal %+v: expired=%t", tc, c.http.expired.Load())
		}
		c.close()
	}
}

func TestLegacyHTTPResponseResumeLimits(t *testing.T) {
	for _, test := range []struct {
		name, initial  string
		gets           int
		refused, large bool
	}{
		{"two attempts", "id: first\nretry: 0\n\n", 2, false, false},
		{"unsafe ID", "id: bad\x01id\nretry: 0\n\n", 0, false, false},
		{"empty priming event", "id:\ndata:\n\n", 0, false, false},
		{"incomplete event", "id: unsent\n", 0, false, false},
		{"GET refused", "id: first\nretry: 0\n\n", 1, true, false},
		{"oversized after ID", "id: first\nretry: 0\n\n", 0, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
			defer c.close()
			c.http.version = "2025-06-18"
			posts, gets := 0, 0
			c.http.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				var body io.Reader
				status := 200
				switch req.Method {
				case "POST":
					posts++
					if req.GetBody != nil {
						t.Fatal("tool request permits replay")
					}
					body = strings.NewReader(test.initial)
					if test.large {
						body = io.MultiReader(body, strings.NewReader("data: "), strings.NewReader(strings.Repeat("x", 16<<20)))
					}
				case "GET":
					gets++
					want := "first"
					if gets == 2 {
						want = "second"
					}
					if req.Header.Get("Last-Event-ID") != want {
						t.Fatal(req.Header)
					}
					body = strings.NewReader("id: second\n\n")
					if test.refused {
						status = 404
					}
				default:
					t.Fatal(req.Method)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
			})
			_, err := c.call("tools/call", map[string]any{"name": "echo", "arguments": json.RawMessage(`{}`)})
			var lost *lostToolCall
			if test.large {
				if err == nil || !strings.Contains(err.Error(), "larger than gx reads") {
					t.Fatalf("oversized: %v", err)
				}
			} else if !errors.As(err, &lost) {
				t.Fatalf("expected lost tool call, got %v", err)
			}
			if posts != 1 || gets != test.gets {
				t.Fatalf("%d POST, %d GET", posts, gets)
			}
		})
	}
}

func TestCancelResumedHTTPToolCall(t *testing.T) {
	c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
	defer c.close()
	c.http.version = "2025-03-26"
	resuming := make(chan struct{})
	cancelled := make(chan int, 1)
	c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			close(resuming)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		var msg struct {
			Method string
			Params struct{ RequestID int }
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			return nil, err
		}
		if msg.Method == "notifications/cancelled" {
			cancelled <- msg.Params.RequestID
			return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
		}
		if msg.Method != "tools/call" {
			return nil, fmt.Errorf("unexpected method %s", msg.Method)
		}
		httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("id: one\nretry: 0\n\n"))}, nil
	})
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- c.withContext(ctx, func() error {
			_, err := c.call("tools/call", map[string]any{"name": "echo", "arguments": json.RawMessage(`{}`)})
			return err
		})
	}()
	select {
	case <-resuming:
		stop()
	case <-ctx.Done():
		t.Fatal("resume did not start")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	select {
	case id := <-cancelled:
		if id != 1 {
			t.Fatalf("cancelled ID %d", id)
		}
	default:
		t.Fatal("original call was not cancelled")
	}
}

func TestLegacySessionRenewalBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, session        string
		repeat404, initFails bool
		calls, inits         int
	}{
		{"sessionless", "", true, false, 1, 0},
		{"second refusal", "old", true, false, 2, 1},
		{"failed initialization", "old", false, true, 1, 1},
		{"renegotiated version", "old", false, false, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
			defer c.close()
			c.version, c.http.version, c.http.session = "2025-06-18", "2025-06-18", tc.session
			old := "old instructions"
			c.instructions = &old
			var calls, inits int
			var firstID string
			c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				response := func(status int, body string) *http.Response {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}
				}
				if r.Method != "POST" {
					return response(405, ""), nil
				}
				var msg struct {
					ID     json.RawMessage
					Method string
				}
				if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
					return nil, err
				}
				r.Body.Close()
				switch msg.Method {
				case "initialize":
					inits++
					if r.Header.Get("Mcp-Session-Id") != "" || r.Header.Get("Mcp-Protocol-Version") != "" {
						return nil, errors.New("stale session on initialize")
					}
					if tc.initFails {
						return response(503, ""), nil
					}
					resp := response(200, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}}`, msg.ID))
					resp.Header.Set("Mcp-Session-Id", "new")
					return resp, nil
				case "notifications/initialized":
					return response(202, ""), nil
				case "tools/call":
					calls++
					if calls == 1 {
						firstID = string(msg.ID)
						return response(404, ""), nil
					}
					if calls != 2 || string(msg.ID) != firstID || r.Header.Get("Mcp-Session-Id") != "new" || r.Header.Get("Mcp-Protocol-Version") != "2025-11-25" {
						return nil, errors.New("invalid retry")
					}
					if tc.repeat404 {
						return response(404, ""), nil
					}
					return response(200, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}`, msg.ID)), nil
				default:
					return nil, fmt.Errorf("unexpected request %s", msg.Method)
				}
			})
			_, err := c.call("tools/call", map[string]any{"name": "echo", "arguments": json.RawMessage(`{}`)})
			if inits == 1 && !tc.initFails && c.instructions != nil {
				t.Fatal("expired session instructions survived renewal")
			}
			if tc.repeat404 && !errors.Is(err, httpStatusError(404)) || tc.initFails && !errors.Is(err, httpStatusError(503)) || !tc.repeat404 && !tc.initFails && err != nil || calls != tc.calls || inits != tc.inits {
				t.Fatalf("calls=%d inits=%d err=%v", calls, inits, err)
			}
		})
	}
}

func TestModernHTTPInterruptedCommandKeepsOtherRequestsAlive(t *testing.T) {
	storage := t.TempDir()
	config := `{"mcpServers":{"remote":{"type":"http","url":"http://localhost/mcp"}}}`
	if err := os.WriteFile(filepath.Join(storage, "mcp.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var runtime Runtime
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if _, err := runtime.Refresh(ctx, storage, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 2)
	release := make(chan struct{})

	var discoveries atomic.Int32
	transport := http.DefaultTransport
	defer func() { http.DefaultTransport = transport }()
	defer runtime.Close() // Join the subscription listener before restoring its transport.
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var msg struct {
			ID     int
			Method string
			Params struct{ Arguments struct{ Tag string } }
		}
		if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
			return nil, err
		}
		var result string
		switch msg.Method {
		case "server/discover":
			discoveries.Add(1)
			result = fmt.Sprintf(`{"resultType":"complete","supportedVersions":[%q],"capabilities":{"tools":{}}}`, modernVersion)
		case "tools/list":
			result = `{"resultType":"complete","tools":[{"name":"echo","inputSchema":{"type":"object"}}],"ttlMs":60000}`
		case "tools/call":
			tag := msg.Params.Arguments.Tag
			if tag != "later" {
				started <- tag
				select {
				case <-req.Context().Done():
					return nil, req.Context().Err()
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-release:
				}
			}
			result = fmt.Sprintf(`{"content":[{"type":"text","text":%q}]}`, tag)
		default:
			return nil, fmt.Errorf("unexpected %s", msg.Method)
		}
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, msg.ID, result)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if _, err := runtime.Search("", "remote"); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, tag string) <-chan error {
		done := make(chan error, 1)
		go func() {
			value, err := runtime.RunCommand(ctx, "mcp_remote_echo", fmt.Sprintf(`{"tag":%q}`, tag), "", nil)
			if err == nil && value != tag+"\n" {
				err = fmt.Errorf("wrong caller received %q", value)
			}
			done <- err
		}()
		return done
	}
	awaitStart := func(tag string) {
		t.Helper()
		select {
		case got := <-started:
			if got != tag {
				t.Fatalf("wanted %s, saw %s", tag, got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	first, cancel := context.WithCancel(ctx)
	defer cancel()
	one := run(first, "one")
	awaitStart("one")
	two := run(ctx, "two")
	awaitStart("two")
	cancel()
	if err := <-one; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted call: %v", err)
	}
	if err := <-run(ctx, "later"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-two:
		t.Fatalf("sibling returned early: %v", err)
	default:
	}
	close(release)
	if err := <-two; err != nil {
		t.Fatal(err)
	}
	if discoveries.Load() != 1 {
		t.Fatalf("rediscovered server %d times", discoveries.Load())
	}
}

func TestHTTPMessageLimit(t *testing.T) {
	for _, contentType := range []string{"application/json", "text/event-stream"} {
		t.Run(contentType, func(t *testing.T) {
			c := openHTTP(context.Background(), &Server{endpoint: "http://localhost"})
			defer c.close()
			for _, size := range []int{maxMessageBytes, maxMessageBytes + 1} {
				prefix, suffix := `{"jsonrpc":"2.0","id":1,"result":{"s":"`, `"}}`
				if contentType == "text/event-stream" {
					prefix = "data: " + prefix
					suffix += "\n\n"
				}
				body := prefix + strings.Repeat("x", size-len(prefix)-len(suffix)) + suffix
				c.http.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				})
				_, err := c.http.exchange(map[string]any{"id": 1, "method": "tools/list"}, true)
				if size == maxMessageBytes && err != nil || size > maxMessageBytes && err == nil {
					t.Fatalf("%d bytes: %v", size, err)
				}
			}
		})
	}
}

// Keep the stream open until the handler returns or the HTTP request is cancelled.
func fixtureEventStream(r *http.Request, write func(io.Writer)) *http.Response {
	reader, writer := io.Pipe()
	stop := context.AfterFunc(r.Context(), func() { reader.CloseWithError(r.Context().Err()) })
	go func() { defer stop(); defer writer.Close(); write(writer) }()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}
}

func TestRefusedHTTPEventsAreScopedToTheirExchange(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	ready := make(chan struct{})
	release := make(chan struct{})
	c := openHTTP(ctx, &Server{endpoint: "http://localhost/mcp"})
	defer c.close()
	c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var msg struct{ ID int }
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			return nil, err
		}
		return fixtureEventStream(r, func(w io.Writer) {
			event := func(data string) { fmt.Fprintf(w, "data: %s\n\n", data) }
			switch msg.ID {
			case 1:
				event("unreadable")
				event(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":1}}`)
				close(ready)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				event(`{"jsonrpc":"2.0","id":"1","result":{"kept":true}}`)
			case 2:
				event(`{"id":1,"result":`)
				event(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":2,"progress":3}}`)
				event("unreadable")
				event(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":2,"progress":3}}`)
				<-r.Context().Done()
			case 3:
				event(`{"jsonrpc":"2.0","id":3,"result":`)
				<-r.Context().Done()
			}
		}), nil
	})
	c.modern = true
	c.refusedGrace = 100 * time.Millisecond
	call := func() error {
		result, err := c.call("tools/call", map[string]any{"name": "slow", "arguments": json.RawMessage(`{}`)})
		if err == nil && string(result["kept"]) != "true" {
			return fmt.Errorf("unexpected result %v", result)
		}
		return err
	}
	first := make(chan error, 1)
	go func() { first <- call() }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	err := call()
	close(release)
	if !errors.Is(err, malformedRound) {
		t.Fatalf("stale progress after malformed event: %v", err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	var rpc *responseError
	if err := call(); !errors.As(err, &rpc) || rpc.Code != -32600 || !strings.Contains(rpc.Message, "invalid reply") {
		t.Fatalf("named malformed event: %v", err)
	}
}

func TestLegacyHTTPRefusalSurvivesResume(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	var calls, resumes, cancels atomic.Int32
	c := openHTTP(ctx, &Server{endpoint: "http://localhost/mcp"})
	defer c.close()
	c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			resumes.Add(1)
			if r.Header.Get("Last-Event-ID") != "bad-event" {
				t.Error(r.Header)
			}
			return fixtureEventStream(r, func(io.Writer) { <-r.Context().Done() }), nil
		}
		var msg struct {
			Method string
			Params struct{ RequestID int }
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			return nil, err
		}
		switch msg.Method {
		case "tools/call":
			calls.Add(1)
			return fixtureEventStream(r, func(w io.Writer) { io.WriteString(w, "id: bad-event\nretry: 0\ndata: unreadable\n\n") }), nil
		case "notifications/cancelled":
			if msg.Params.RequestID != 1 {
				t.Error(msg)
			}
			cancels.Add(1)
			return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
		default:
			return nil, fmt.Errorf("unexpected method %s", msg.Method)
		}
	})
	c.http.version = "2025-06-18"
	c.refusedGrace = 100 * time.Millisecond
	_, err := c.call("tools/call", map[string]any{"name": "slow", "arguments": json.RawMessage(`{}`)})
	if !errors.Is(err, malformedRound) || calls.Load() != 1 || resumes.Load() != 1 || cancels.Load() != 1 {
		t.Fatalf("err %v, calls %d, resumes %d, cancellations %d", err, calls.Load(), resumes.Load(), cancels.Load())
	}
}

func TestMalformedHTTPBodyEndsCallAndConnectionRemainsUsable(t *testing.T) {
	c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
	defer c.close()
	c.modern = true
	responses := []string{"not JSON", `{"jsonrpc":"2.0","id":2,"result":[]}`, `{"jsonrpc":"2.0","id":3,"result":{}}`}
	c.http.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		raw := responses[0]
		responses = responses[1:]
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw))}, nil
	})
	for i := 0; i < 3; i++ {
		_, err := c.call("tools/call", map[string]any{"name": "echo", "arguments": json.RawMessage(`{}`)})
		if i < 2 && !errors.Is(err, malformedRound) || i == 2 && err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
}

func TestHTTPToolListDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		status          int
		typ, body, want string
	}{
		{200, "text/event-stream", `{"id":1,"jsonrpc":"2.0","result":{},"resul\u0074":{}}`, errDuplicate.Error()},
		{200, "text/event-stream", `{"id":1,"jsonrpc":"2.0","result":`, errListUnreadable.Error()},
		{200, "text/event-stream", `{"id":1,"jsonrpc":"2.0","error":{"code":-32600,"message":"invalid reply"}}`, "the server answered the list with an error"},
		{200, "application/json", `{"id":1,"jsonrpc":"2.0","result":{"tools":null}}`, `"tools" is not a list`},
		{200, "application/json", "broken", errListUnreadable.Error()},
		{200, "text/plain", "private", "the list is not valid JSON"},
		{403, "text/plain", "private", "the server answered the list with HTTP 403"},
		{429, "text/plain", "private", "the server answered the list with HTTP 429, which is temporary"},
		{500, "text/plain", "private", "the server answered the list with HTTP 500"},
		{503, "text/plain", "private", "the server answered the list with HTTP 503, which is temporary"},
	} {
		c := openHTTP(context.Background(), &Server{endpoint: "http://localhost/mcp"})
		c.modern = true
		c.http.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			body := tc.body
			if tc.typ == "text/event-stream" {
				body = "data: " + body + "\n\n"
			}
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.typ}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		err := c.list(&Server{})
		c.close()
		if err == nil || err.Error() != tc.want {
			t.Errorf("%d %s %q: got %v, want %s", tc.status, tc.typ, tc.body, err, tc.want)
		}
	}
}

func TestLegacyHTTPCompletionAfterEditorTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c := openHTTP(ctx, &Server{endpoint: "http://localhost/mcp"})
	defer c.close()
	c.version = "2025-11-25"
	c.http.version = c.version
	c.editorInput = EditorURL
	accepted := make(chan struct{})
	published := 0
	c.http.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			var events strings.Builder
			for _, id := range []string{"unknown", "consent", "consent"} {
				fmt.Fprintf(&events, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/elicitation/complete\",\"params\":{\"elicitationId\":%q}}\n\n", id)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(events.String()))}, nil
		}
		defer r.Body.Close()
		var msg map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			return nil, err
		}
		if msg["method"] == nil {
			if string(msg["id"]) != "9001" || string(msg["result"]) != `{"action":"accept"}` {
				return nil, fmt.Errorf("unexpected consent response %v", msg)
			}
			close(accepted)
			return &http.Response{StatusCode: 202, Header: http.Header{}, Body: http.NoBody}, nil
		}
		reader, writer := io.Pipe()
		go func() {
			defer writer.Close()
			fmt.Fprint(writer, "data: "+`{"jsonrpc":"2.0","id":9001,"method":"elicitation/create","params":{"mode":"url","message":"Approve","elicitationId":"consent","url":"https://example.test/consent"}}`+"\n\n")
			select {
			case <-accepted:
			case <-r.Context().Done():
				return
			}
			fmt.Fprintf(writer, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[]}}\n\n", msg["id"])
		}()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
	})
	ask := func(ctx context.Context, server string, form Form) (FormAnswer, error) {
		if form.Browser == nil || form.Browser.id != "consent" {
			return FormAnswer{}, errors.New("missing consent request")
		}
		return FormAnswer{Action: "accept", OnComplete: func() { published++ }}, nil
	}
	_, err := c.legacyTool(ctx, "fixture", map[string]any{"name": "echo"}, ask)
	if err != nil || published != 0 {
		t.Fatalf("tool returned %v with %d completions", err, published)
	}
	c.http.legacyListenOnce(ctx, c.rpcClient, "", func(string) {})
	if published != 1 {
		t.Fatalf("received %d completions", published)
	}
}
