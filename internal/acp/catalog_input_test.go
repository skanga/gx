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
	"gx/internal/model"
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
			input.request = packet{ID: json.RawMessage("7"), Method: "session/new"}
			interrupted := input.watch(ctx, func(wait context.Context) {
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

func TestCancelSessionDuringCatalogRequest(t *testing.T) {
	for _, method := range []string{"session/new", "session/load", "session/resume"} {
		t.Run(method, func(t *testing.T) { checkCancelSessionCatalog(t, method) })
	}
}

func checkCancelSessionCatalog(t *testing.T, method string) {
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
			var saved *session.Session
			if id == "" {
				saved, err = session.Open(storage, cwd, false)
			} else {
				saved, err = session.OpenID(storage, cwd, id)
			}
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
	params := object{"cwd": root}
	if method != "session/new" {
		saved, err := session.Open(storage, root, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := saved.Append(model.Message{Role: "user", Content: "remember"}); err != nil {
			t.Fatal(err)
		}
		params["sessionId"] = saved.ID()
		if err := saved.Close(); err != nil {
			t.Fatal(err)
		}
	}
	send.Encode(object{"jsonrpc": "2.0", "id": "new", "method": method, "params": params})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("catalog request did not start")
	}
	send.Encode(object{"jsonrpc": "2.0", "id": 3, "method": "session/list", "params": object{"cwd": root}})
	if method == "session/new" {
		send.Encode(object{"jsonrpc": "2.0", "method": "$/cancel_request", "params": object{"requestId": "new"}})
	} else {
		send.Encode(object{"jsonrpc": "2.0", "method": "session/cancel", "params": object{"sessionId": params["sessionId"]}})
	}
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
	if id, ok := params["sessionId"].(string); ok {
		reopened, err := session.OpenID(storage, root, id)
		if err != nil {
			t.Fatal(err)
		}
		reopened.Close()
	}
	writer.Close()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

func TestCatalogCancelTarget(t *testing.T) {
	for _, method := range []string{"session/new", "session/load", "session/resume", "session/set_config_option"} {
		request := packet{Method: method, ID: json.RawMessage(`"seven"`), Params: json.RawMessage(`{"sessionId":"s-1"}`)}
		opens := method == "session/load" || method == "session/resume"
		for _, tc := range []struct {
			line string
			want bool
		}{
			{`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s-1"}}`, opens},
			{`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s-2"}}`, false},
			{`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":1}}`, false},
			{`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s-1"},"id":9}`, false},
			{`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"seven"}}`, true},
			{`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"seven"},"result":1}`, false},
		} {
			if got := cancelsCatalog([]byte(tc.line), request); got != tc.want {
				t.Errorf("%s %s cancelled=%v", method, tc.line, got)
			}
		}
	}
	for _, levels := range []int{255, 256} {
		line := `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":7,"padding":` + strings.Repeat("[", levels) + strings.Repeat("]", levels) + `}}`
		if got := cancelsCatalog([]byte(line), packet{ID: json.RawMessage("7")}); got != (levels == 255) {
			t.Errorf("depth %d cancelled=%v", levels+1, got)
		}
	}
}

func TestCancelledRefreshKeepsOptionsAndRetries(t *testing.T) {
	for _, method := range []string{"session/load", "session/resume", "session/set_config_option"} {
		t.Run(method, func(t *testing.T) {
			saved, err := session.Open(t.TempDir(), t.TempDir(), false)
			if err != nil {
				t.Fatal(err)
			}
			defer saved.Close()
			in, out, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			defer out.Close()
			request := packet{ID: json.RawMessage("8"), Method: method, Params: json.RawMessage(`{"sessionId":"saved"}`)}
			input := &catalogInput{file: in, reader: bufio.NewReader(in), request: request}
			calls := 0
			client := &provider.Client{Protocol: "codex", Model: "old", APIKey: "fixture", HTTP: &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					msg := object{"jsonrpc": "2.0", "method": "session/cancel", "params": object{"sessionId": "saved"}}
					if method == "session/set_config_option" {
						msg["method"] = "$/cancel_request"
						msg["params"] = object{"requestId": 8}
					}
					if err := json.NewEncoder(out).Encode(msg); err != nil {
						return nil, err
					}
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				rows := `{"models":[{"slug":"gpt-5.6-luna","supported_in_api":true,"visibility":"list"}]}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(rows))}, nil
			})}}
			s := server{input: input, opts: Options{NewProvider: func(string) *provider.Client { return client }}}
			v := &active{a: &agent.Agent{Provider: client, Session: saved}, catalog: []provider.CatalogModel{{ID: "old"}}}
			_, options := s.configOptions(context.Background(), v)
			if calls != 1 || !v.catalogChecked.IsZero() || len(v.catalog) != 1 || v.catalog[0].ID != "old" || options[1]["currentValue"] != "old" {
				t.Fatalf("cancelled refresh changed options: %+v, calls %d", options, calls)
			}
			if _, _, err := readFrame(input.reader); err != nil {
				t.Fatal(err)
			}
			input.request = packet{ID: json.RawMessage("9"), Method: "session/set_config_option"}
			s.configOptions(context.Background(), v)
			if calls != 2 || len(v.catalog) != 1 || v.catalog[0].ID != "gpt-5.6-luna" || v.catalogChecked.IsZero() {
				t.Fatalf("retry: %+v, calls %d", v.catalog, calls)
			}
		})
	}
}

func TestCancelInitializeCatalog(t *testing.T) {
	for _, end := range []string{"cancel", "eof"} {
		t.Run(end, func(t *testing.T) {
			in, out, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			defer out.Close()
			ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			p := packet{ID: json.RawMessage("1"), Method: "initialize", Params: json.RawMessage(`{"protocolVersion":1}`)}
			s := server{input: &catalogInput{reader: bufio.NewReader(in), file: in, request: p}}
			s.opts.Authenticate = func(ctx context.Context) error {
				return CheckLaunchCatalog(ctx, func(wait context.Context) error {
					io.WriteString(out, `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"other"}}`+"\n")
					io.WriteString(out, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":2}}`+"\n")
					select {
					case <-wait.Done():
						t.Error("unrelated cancellation")
					case <-time.After(20 * time.Millisecond):
					}
					if end == "eof" {
						out.Close()
					} else {
						io.WriteString(out, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":1}}`+"\n")
					}
					<-wait.Done()
					return wait.Err()
				})
			}
			_, issue := s.dispatch(ctx, p)
			if ctx.Err() != nil || s.initialized || issue == nil || *issue != (rpcError{-32800, "Request cancelled"}) {
				t.Fatal(ctx.Err(), issue)
			}
			if end == "cancel" {
				s.opts.Authenticate = func(context.Context) error { return nil }
				if _, issue = s.dispatch(ctx, p); issue != nil || !s.initialized {
					t.Fatal(issue)
				}
			}
		})
	}
}
