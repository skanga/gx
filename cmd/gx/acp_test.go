package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gx/internal/acp"
	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/testutil"
	"gx/internal/workspace"
)

type editorTransport func(*http.Request) (*http.Response, error)

func (f editorTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEditorRoutesToSelectedModelAndRestoresConnection(t *testing.T) {
	storage, repo := t.TempDir(), testutil.Workspace(t)
	type obj = map[string]any
	trace := filepath.Join(storage, "trace.log")
	t.Setenv("GX_TRACE_LOG", trace)
	t.Setenv("GX_TRACE_SCOPES", "provider")
	const credential = "editor-catalog-test-token"
	authPath := filepath.Join(storage, "codex.json")
	login := fmt.Sprintf(`{"access_token":%q,"refresh_token":"editor-refresh","account_id":"editor-account","expires_at":%q}`, credential, time.Now().Add(time.Hour).Format(time.RFC3339))
	if err := os.WriteFile(authPath, []byte(login), 0600); err != nil {
		t.Fatal(err)
	}
	var catalogRequests int
	var sent []string
	factory := func(name string) *provider.Client {
		c := &provider.Client{Protocol: name, Model: "launch-model", Connection: &profile.ModProvider{Name: name, Protocol: "openai-chat-completions", BaseURL: "https://" + name + ".invalid/v1"}}
		if name == "codex" {
			c.Connection = nil
			c.AuthPath = authPath
			c.HTTP = &http.Client{Transport: editorTransport(func(r *http.Request) (*http.Response, error) {
				catalogRequests++
				if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/models") || r.Header.Get("Authorization") != "Bearer "+credential {
					t.Error("unexpected Codex catalog request")
				}
				return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(credential))}, nil
			})}
			return c
		}
		if name == "local" {
			c.Connection.Defaults.Efforts = []profile.ConnectionEffort{{Name: "low", Fields: map[string]json.RawMessage{"reasoning_effort": json.RawMessage(`"low"`)}}}
			c.Connection.HasDefaults = true
		}
		if name == "remote" {
			c.Connection.Defaults.Efforts = []profile.ConnectionEffort{{Name: "high", Fields: map[string]json.RawMessage{"reasoning_effort": json.RawMessage(`"high"`)}}}
			c.Connection.HasDefaults = true
		}
		if name == "missing" {
			c.Connection.Sends = []profile.ModSend{{Env: "GX_EDITOR_MISSING_KEY", Header: "Authorization"}}
		}
		c.HTTP = &http.Client{Transport: editorTransport(func(r *http.Request) (*http.Response, error) {
			var body struct {
				Model  string
				Tools  []struct{ Function struct{ Name string } }
				Effort string `json:"reasoning_effort"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			hasSubagent := false
			for _, tool := range body.Tools {
				if tool.Function.Name == "subagent" {
					hasSubagent = true
				}
			}
			if !hasSubagent {
				t.Error("ACP prompt did not advertise subagent")
			}
			sent = append(sent, r.URL.Host+" "+body.Model+" "+body.Effort)
			stream := "data: " + `{"choices":[{"delta":{"content":"reply"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
		})}
		return c
	}
	t.Setenv("GX_EDITOR_MISSING_KEY", "")
	if err := profile.SaveModel(storage, factory("remote").ConnectionID(), "remote-model"); err != nil {
		t.Fatal(err)
	}
	opts := editorOptions(storage, "ask", true, "low", nil, nil, "local", "", []string{"local", "remote", "missing", "codex"}, factory, editorLaunch{})
	var id string
	var replay []string
	config := func(reply obj, key string) string {
		t.Helper()
		result, ok := reply["result"].(obj)
		if !ok {
			t.Fatal(reply)
		}
		for _, entry := range result["configOptions"].([]any) {
			o := entry.(obj)
			if o["id"] == key {
				return o["currentValue"].(string)
			}
		}
		t.Fatal(reply)
		return ""
	}
	for _, method := range []string{"session/new", "session/resume"} {
		func() {
			request, stop := openEditorTest(t, opts, &replay)
			defer stop()
			request("initialize", obj{"protocolVersion": 1})
			reply := request(method, obj{"cwd": repo, "sessionId": id})
			if method == "session/resume" {
				if config(reply, "provider") != "remote" || config(reply, "model") != "unlisted" || config(reply, "effort") != "high" {
					t.Fatal(reply)
				}
				return
			}
			if config(reply, "provider") != "local" || config(reply, "model") != "launch-model" {
				t.Fatal(reply)
			}
			id = reply["result"].(obj)["sessionId"].(string)
			set := func(key, value string) obj {
				return request("session/set_config_option", obj{"sessionId": id, "configId": key, "value": value})
			}
			if r := set("provider", "remote"); config(r, "model") != "remote-model" {
				t.Fatal(r)
			}
			if r := set("model", "unlisted"); config(r, "model") != "unlisted" {
				t.Fatal(r)
			}
			if r := set("effort", "high"); config(r, "effort") != "high" {
				t.Fatal(r)
			}
			for _, bad := range []obj{set("effort", "unsupported"), set("provider", "missing"), set("provider", "unknown"), set("model", " invalid")} {
				if bad["error"] == nil {
					t.Fatal(bad)
				}
			}
			failed := set("provider", "codex")
			failure, _ := failed["error"].(obj)
			if failure["message"] != "Codex subscription did not answer (HTTP 503), so gx could not load its model list. Try again in a moment." || catalogRequests == 0 || strings.Contains(fmt.Sprint(failed), credential) {
				t.Fatal("missing or unsafe Codex catalog diagnostic")
			}
			data, err := os.ReadFile(trace)
			if err != nil || !strings.Contains(string(data), "acp catalog rejected provider=codex category=gateway_unavailable http_status=503") || strings.Contains(string(data), credential) {
				t.Fatal("missing or unsafe Codex catalog trace", err)
			}
			if r := set("provider", "remote"); config(r, "model") != "unlisted" {
				t.Fatal(r)
			}
			if r := request("session/prompt", obj{"sessionId": id, "prompt": []obj{{"type": "text", "text": "hello"}}}); r["result"].(obj)["stopReason"] != "end_turn" {
				t.Fatal(r)
			}
			destination := testutil.Workspace(t)
			moved := request("session/load", obj{"sessionId": id, "cwd": destination, "mcpServers": []obj{}})
			if config(moved, "model") != "unlisted" || !slices.Equal(replay, []string{"hello", "reply"}) {
				t.Fatal(moved, replay)
			}
			for _, dir := range []string{repo, destination} {
				page := request("session/list", obj{"cwd": dir})
				rows := page["result"].(obj)["sessions"].([]any)
				if dir == repo && len(rows) != 0 {
					t.Fatalf("old workspace still lists session: %v", rows)
				}
				if dir == destination && (len(rows) != 1 || rows[0].(obj)["sessionId"] != id || rows[0].(obj)["title"] != "hello") {
					t.Fatalf("moved conversation missing: %v", rows)
				}
			}

		}()
	}
	for _, override := range []string{"", "auto"} {
		opts = editorOptions(storage, "auto", override != "", "", nil, nil, "local", "", []string{"local"}, factory, editorLaunch{})
		func() {
			request, stop := openEditorTest(t, opts, &replay)
			defer stop()
			request("initialize", obj{"protocolVersion": 1})
			if err := profile.SavePermissionMode(storage, "ask"); err != nil {
				t.Fatal(err)
			}
			created := request("session/new", obj{"cwd": repo})
			check := func(reply obj, saved string) {
				t.Helper()
				want := saved
				if override != "" {
					want = override
				}
				if mode := config(reply, "mode"); mode != want {
					t.Fatalf("override %q saved %q: got mode %q, want %q", override, saved, mode, want)
				}
			}
			check(created, "ask")
			sessionID := created["result"].(obj)["sessionId"]
			selected := request("session/set_config_option", obj{"sessionId": sessionID, "configId": "mode", "value": "full-access"})
			if config(selected, "mode") != "full-access" {
				t.Fatal(selected)
			}
			if err := profile.SavePermissionMode(storage, "ask"); err != nil {
				t.Fatal(err)
			}
			check(request("session/resume", obj{"sessionId": sessionID}), "ask")
			check(request("session/new", obj{"cwd": repo}), "ask")
			destination := testutil.Workspace(t)
			settings := fmt.Sprintf(`{"workspaces":{%q:{"permission_mode":"full-access"}}}`, destination)
			if err := os.WriteFile(filepath.Join(storage, profile.SettingsFile), []byte(settings), 0600); err != nil {
				t.Fatal(err)
			}
			check(request("session/new", obj{"cwd": destination}), "full-access")
			check(request("session/new", obj{"cwd": repo}), "ask")
		}()
	}
	if !slices.Equal(sent, []string{"remote.invalid unlisted high"}) {
		t.Fatal(sent)
	}
}

func TestEditorUltrafastLaunchOverride(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	ctx := context.Background()
	off, on := false, true
	for _, baseline := range []bool{false, true} {
		for _, override := range []*bool{nil, &off, &on} {
			root, store := t.TempDir(), t.TempDir()
			if err := profile.SetUltrafastDefault(store, root, baseline); err != nil {
				t.Fatal(err)
			}
			factory := func(string) *provider.Client { return &provider.Client{Protocol: "gateway", Model: "openai/demo"} }
			expected := baseline
			if override != nil {
				expected = *override
			}
			options := editorOptions(store, "ask", true, "", nil, override, "gateway", "gateway", []string{"gateway"}, factory, editorLaunch{})
			id := ""
			for i := 0; i < 3; i++ {
				if i == 2 {
					options = editorOptions(store, "ask", true, "", nil, nil, "gateway", "gateway", []string{"gateway"}, factory, editorLaunch{})
					expected = baseline
				}
				a, err := options.Open(ctx, root, id)
				if err != nil {
					t.Fatal(err)
				}
				id = a.Session.ID()
				got := a.Provider.(*provider.Client).UltrafastMode()
				if got != expected || a.Session.UltrafastMode(nil) != baseline {
					t.Errorf("open %d: active=%v saved=%v want %v/%v", i, got, a.Session.UltrafastMode(nil), expected, baseline)
				}
				if err := a.Session.Append(model.Message{Role: "user", Content: "saved"}); err != nil {
					t.Fatal(err)
				}
				if err := a.Session.Close(); err != nil {
					t.Fatal(err)
				}
				if err := profile.SetUltrafastDefault(store, root, !baseline); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestEditorLaunchUsage(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		problem string
	}{
		{[]string{"--bogus"}, "unknown flag --bogus"},
		{[]string{"--model"}, "--model needs a value"},
		{[]string{"--log-file"}, "--log-file needs a value"},
		{[]string{"--permission-mode", "never"}, "invalid value for --permission-mode: never"},
		{[]string{"--effort", "high effort"}, "invalid value for --effort: high effort"},
		{[]string{"--provider-order", "a"}, "unknown flag --provider-order"},
		{[]string{"--add-dir", "."}, "unknown flag --add-dir; it goes before the command: gx --add-dir <path> acp"},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "acp"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir())
		var out, diag strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &diag
		err := cmd.Run()
		if err == nil || cmd.ProcessState.ExitCode() != 2 || out.Len() != 0 || diag.String() != "gx acp: "+tc.problem+"\nusage: "+acpUsage+"\n" {
			t.Fatalf("%v: %v stdout=%q stderr=%q", tc.args, err, out.String(), diag.String())
		}
	}
}

func TestEditorLaunchWorkspaceOverrides(t *testing.T) {
	store, extra := t.TempDir(), testutil.Workspace(t)
	factory := func(string) *provider.Client { return &provider.Client{Protocol: "chat", Model: "example"} }
	opts := editorOptions(store, "ask", true, "", nil, nil, "chat", "chat", []string{"chat"}, factory, editorLaunch{
		directories: profile.DirectoryLaunch{Added: []string{extra}, SuppressSaved: true},
		placement:   workspace.ToolPlacement{"read_file": true},
	})
	for range 2 {
		root := testutil.Workspace(t)
		saved := testutil.Workspace(t)
		if _, _, err := profile.ChangeDirectories(store, root, "add", saved); err != nil {
			t.Fatal(err)
		}
		a, err := opts.Open(context.Background(), root, "")
		if err != nil {
			t.Fatal(err)
		}
		defer a.Session.Close()
		want, err := filepath.EvalSymlinks(extra)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(a.Workspace.AdditionalDirectories, []string{want}) || !a.Workspace.Placement["read_file"] {
			t.Fatalf("workspace directories %q, placement %v", a.Workspace.AdditionalDirectories, a.Workspace.Placement)
		}
	}
}

func TestEditorSwitchWhileChildWorks(t *testing.T) {
	testEditorSwitchWhileChildWorks(t, false)
}

func TestEditorAddsFirstServerWhileChildWorks(t *testing.T) {
	testEditorSwitchWhileChildWorks(t, true)
}

func testEditorSwitchWhileChildWorks(t *testing.T, addServer bool) {
	type obj = map[string]any
	storage, root := t.TempDir(), testutil.Workspace(t)
	wire := filepath.Join(storage, "wire")
	var servers []obj
	if addServer {
		python, err := exec.LookPath("python3")
		if err != nil {
			t.Skip(err)
		}
		script, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
		if err != nil {
			t.Fatal(err)
		}
		servers = []obj{{"name": "fixture", "command": python, "args": []string{script}, "env": []obj{{"name": "MODE", "value": "modern"}, {"name": "WIRE", "value": wire}, {"name": "EXPECTED_DIR", "value": root}}, "_meta": obj{"fx": obj{"shared": false, "alwaysLoaded": false}}}}
	}
	const runEcho = `{"run":"mcp_fixture_echo","arguments":{"text":"hello","count":3,"items":["x",2]}}`
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("child tool result"), 0600); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(storage, "trace.log")
	t.Setenv("GX_TRACE_LOG", trace)
	t.Setenv("GX_TRACE_SCOPES", "acp")
	t.Setenv("GX_TEST_REMOTE_CREDENTIAL", "remote-test-token")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	type observation struct{ host, model, credential string }
	observations := make(chan observation, 10)
	factory := func(name string) *provider.Client {
		conn := &profile.ModProvider{Name: name, Protocol: "openai-chat-completions", BaseURL: "https://" + name + ".invalid/v1"}
		if name == "remote" {
			conn.Sends = []profile.ModSend{{Env: "GX_TEST_REMOTE_CREDENTIAL", Header: "X-Test-Key"}}
		}
		client := &provider.Client{Protocol: name, Model: "initial", Connection: conn}
		client.HTTP = &http.Client{Transport: editorTransport(func(r *http.Request) (*http.Response, error) {
			var body struct {
				Model    string
				Messages []struct {
					Role, Content string
					ToolCallID    string `json:"tool_call_id"`
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			last := body.Messages[len(body.Messages)-1]
			t.Logf("request %s %s %.900q", name, last.Role, last.Content)
			observed := observation{r.URL.Host, body.Model, r.Header.Get("X-Test-Key")}
			delta := obj{"content": "finished"}
			reason := "stop"
			tool := func(id, name, args string) {
				delta = obj{"tool_calls": []obj{{"index": 0, "id": id, "type": "function", "function": obj{"name": name, "arguments": args}}}}
				reason = "tool_calls"
			}
			switch {
			case last.Role == "user" && last.Content == "delegate":
				tool("delegate-id", "subagent", `{"request":{"action":"message","agent":"worker","message":"hold the child" }}`)
			case last.Role == "user" && strings.HasPrefix(last.Content, "hold the child"):
				observations <- observed
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				if addServer {
					tool("child-echo", "toolbox", runEcho)
				} else {
					tool("read-id", "read_file", `{"path":"note.txt"}`)
				}
			case last.Role == "tool" && last.ToolCallID == "child-echo":
				if !strings.Contains(last.Content, "No tool named mcp_fixture_echo is in the toolbox. Use toolbox search to find it.") {
					t.Errorf("child toolbox result: %q", last.Content)
				}
				tool("read-id", "read_file", `{"path":"note.txt"}`)
			case last.Role == "user" && strings.HasPrefix(last.Content, "Use the new server"):
				tool("parent-echo", "toolbox", runEcho)
			case last.Role == "tool" && last.ToolCallID == "parent-echo":
				if !strings.Contains(last.Content, "STDIO_ECHO_OK") {
					t.Errorf("parent toolbox result: %q", last.Content)
				}
			case last.Role == "tool" && last.ToolCallID == "read-id":
				if !strings.Contains(last.Content, "child tool result") {
					return nil, fmt.Errorf("missing child tool result: %s", last.Content)
				}
				observations <- observed
				delta = obj{"content": "child completed old route"}
			case last.Role == "user" && (strings.HasPrefix(last.Content, "follow up") || strings.Contains(last.Content, "child completed old route")):
				observations <- observed
			}
			data, _ := json.Marshal(obj{"choices": []obj{{"delta": delta, "finish_reason": reason}}})
			stream := "data: " + string(data) + "\n\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
		})}
		return client
	}
	if err := profile.SaveModel(storage, "remote", "remote-default"); err != nil {
		t.Fatal(err)
	}
	opts := editorOptions(storage, "full-access", true, "", nil, nil, "local", "", []string{"local", "remote"}, factory, editorLaunch{})
	in, send := io.Pipe()
	recv, out := io.Pipe()
	ended := make(chan error, 1)
	go func() { err := acp.Serve(ctx, in, out, opts); out.Close(); ended <- err }()
	defer func() { cancel(); send.Close(); recv.Close(); <-ended }()
	replies := make(chan obj, 16)
	go func() {
		defer close(replies)
		dec := json.NewDecoder(recv)
		for {
			var m obj
			if dec.Decode(&m) != nil {
				return
			}
			if m["id"] != nil {
				replies <- m
			}
		}
	}()
	enc := json.NewEncoder(send)
	request := func(id, method string, params obj) {
		t.Helper()
		if err := enc.Encode(obj{"id": id, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
	}
	reply := func() obj {
		t.Helper()
		select {
		case m := <-replies:
			if m == nil || m["error"] != nil {
				t.Fatal("unexpected reply", m)
			}
			return m
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	request("init", "initialize", obj{"protocolVersion": 1})
	reply()
	request("new", "session/new", obj{"cwd": root})
	id := reply()["result"].(obj)["sessionId"]
	prompt := func(label, text string) {
		request(label, "session/prompt", obj{"sessionId": id, "prompt": []obj{{"type": "text", "text": text}}})
	}
	prompt("first", "delegate")
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("child did not start")
	}
	request("cancel", "session/cancel", obj{"sessionId": id})
	reply()
	reply()
	reload := obj{"sessionId": id, "cwd": root}
	if addServer {
		reload["mcpServers"] = servers
	}
	request("reload", "session/load", reload)
	reply()
	data, err := os.ReadFile(trace)
	if err != nil || !strings.Contains(string(data), fmt.Sprintf("event=model_catalog_refresh_skipped session=%s reason=subagents_working", id)) {
		t.Fatal("reload did not record deferred catalog refresh", err)
	}
	if addServer && strings.Contains(string(data), "event=reload_mcp_in_place") {
		t.Fatal("initial server addition reported an in-place reload")
	}
	for _, cfg := range [][2]string{{"provider", "remote"}, {"model", "remodeled"}} {
		request("set", "session/set_config_option", obj{"sessionId": id, "configId": cfg[0], "value": cfg[1]})
		reply()
	}
	close(release)
	prompt("next", "follow up")
	reply()
	if addServer {
		if _, err := os.Stat(wire); !os.IsNotExist(err) {
			t.Fatal("new server started before parent requested it", err)
		}
		prompt("parent", "Use the new server")
		reply()
		data, err := os.ReadFile(wire)
		if err != nil || strings.Count(string(data), "tools/call") != 1 {
			t.Fatal("expected one call to the added MCP server", string(data), err)
		}
	}
	close(observations)
	counts := map[observation]int{}
	for o := range observations {
		counts[o]++
	}
	if len(counts) != 2 || counts[observation{"local.invalid", "initial", ""}] != 2 || counts[observation{"remote.invalid", "remodeled", "remote-test-token"}] != 2 {
		t.Fatalf("provider requests: %v", counts)
	}
}

func openEditorTest(t *testing.T, opts acp.Options, replay *[]string) (func(string, map[string]any) map[string]any, func()) {
	in, send := io.Pipe()
	recv, out := io.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- acp.Serve(context.Background(), in, out, opts); out.Close() }()
	enc, dec := json.NewEncoder(send), json.NewDecoder(recv)
	return func(method string, params map[string]any) map[string]any {
			t.Helper()
			if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": method, "method": method, "params": params}); err != nil {
				t.Fatal(err)
			}
			for {
				var m map[string]any
				if err := dec.Decode(&m); err != nil {
					t.Fatal(err)
				}
				if m["id"] == method {
					if method == "session/new" && m["error"] == nil {
						var notice struct {
							Method string
							Params struct {
								Update struct{ SessionUpdate string }
							}
						}
						if err := dec.Decode(&notice); err != nil || notice.Method != "session/update" || notice.Params.Update.SessionUpdate != "available_commands_update" {
							t.Fatal(notice, err)
						}
					}
					return m
				}
				if replay != nil && method == "session/load" && m["method"] == "session/update" {
					update := m["params"].(map[string]any)["update"].(map[string]any)
					if kind := update["sessionUpdate"]; kind == "user_message_chunk" || kind == "agent_message_chunk" {
						*replay = append(*replay, update["content"].(map[string]any)["text"].(string))
					}
				}
				if m["method"] != "session/update" {
					t.Fatal(m)
				}
			}
		}, func() {
			send.Close()
			recv.Close()
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
		}
}

func TestEditorCodexSwitchAndRefresh(t *testing.T) {
	type obj = map[string]any
	storage := t.TempDir()
	auth := filepath.Join(storage, "codex.json")
	titles := false
	if _, err := profile.SetJSONBoolSetting(storage, profile.SessionTitles, &titles); err != nil {
		t.Fatal(err)
	}
	const initial = "fixture-access"
	const account = "fixture-account"
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account"}}`))
	rotated := "header." + claims + ".signature"
	login, _ := json.Marshal(obj{"account_id": account, "access_token": initial, "refresh_token": "fixture-refresh", "expires_at": time.Now().Add(time.Hour)})
	if err := os.WriteFile(auth, login, 0600); err != nil {
		t.Fatal(err)
	}
	var requests []string
	response := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
	}
	api := &http.Client{Transport: editorTransport(func(r *http.Request) (*http.Response, error) {
		path := r.URL.Host + r.URL.Path
		token := r.Header.Get("Authorization")
		accountID := r.Header.Get("ChatGPT-Account-ID")
		if r.URL.Host != "chatgpt.com" && (accountID != "" || token != "") {
			return nil, fmt.Errorf("unexpected credential on %s", path)
		}
		prior := slices.Contains(requests, path)
		requests = append(requests, path)
		switch path {
		case "chatgpt.com/backend-api/codex/models":
			if accountID != account || token != "Bearer "+initial {
				t.Error("incorrect catalog credentials")
			}
			return response(200, `{"models":[{"slug":"gpt-5.6-sol","visibility":"list","supported_in_api":true},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`), nil
		case "chatgpt.com/backend-api/codex/responses":
			var body struct{ Model string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "gpt-5.6-sol" || accountID != account {
				t.Error("incorrect Codex request")
			}
			if !prior {
				if token != "Bearer "+initial {
					t.Error("incorrect initial credential")
				}
				return response(401, "{}"), nil
			}
			if token != "Bearer "+rotated {
				t.Error("incorrect refreshed credential")
			}
			return response(200, "data: "+`{"type":"response.output_text.delta","delta":"ok"}`+"\n\ndata: "+`{"type":"response.completed","response":{"status":"completed"}}`+"\n\n"), nil
		case "auth.openai.com/oauth/token":
			var grant map[string]string
			if json.NewDecoder(r.Body).Decode(&grant) != nil || grant["refresh_token"] != "fixture-refresh" || grant["grant_type"] != "refresh_token" {
				t.Error("unexpected refresh grant")
			}
			return response(200, fmt.Sprintf(`{"access_token":%q,"expires_in":3600}`, rotated)), nil
		case "local.invalid/v1/chat/completions":
			return response(200, "data: "+`{"choices":[{"delta":{"content":"local"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n"), nil
		default:
			return nil, fmt.Errorf("unexpected route %s", path)
		}
	})}
	factory := func(name string) *provider.Client {
		c := &provider.Client{HTTP: api, Protocol: name, AuthPath: auth, Model: "local-model"}
		if name == "local" {
			c.Connection = &profile.ModProvider{Name: name, Protocol: "openai-chat-completions", BaseURL: "https://local.invalid/v1"}
		}
		return c
	}
	if err := profile.SaveModel(storage, factory("local").ConnectionID(), "local-model"); err != nil {
		t.Fatal(err)
	}
	opts := editorOptions(storage, "ask", true, "", nil, nil, "local", "", []string{"local", "codex"}, factory, editorLaunch{})
	call, stop := openEditorTest(t, opts, nil)
	defer stop()
	call("initialize", obj{"protocolVersion": 1})
	newSession := call("session/new", obj{"cwd": testutil.Workspace(t)})
	id := newSession["result"].(obj)["sessionId"]
	set := func(key, value string) {
		t.Helper()
		reply := call("session/set_config_option", obj{"sessionId": id, "configId": key, "value": value})
		if reply["error"] != nil {
			t.Fatal(reply)
		}
	}
	prompt := func(text string) {
		t.Helper()
		reply := call("session/prompt", obj{"sessionId": id, "prompt": []obj{{"type": "text", "text": text}}})
		if result, ok := reply["result"].(obj); !ok || result["stopReason"] != "end_turn" {
			t.Fatal(reply)
		}
	}
	set("provider", "codex")
	set("model", "gpt-5.6-sol")
	prompt("Answer directly.")
	prompt("Answer again.")
	set("provider", "local")
	prompt("Answer on the original provider.")
	const codex = "chatgpt.com/backend-api/codex/"
	if !slices.Equal(requests, []string{codex + "models", codex + "responses", "auth.openai.com/oauth/token", codex + "responses", codex + "responses", "local.invalid/v1/chat/completions"}) {
		t.Fatal(requests)
	}
}

func TestEditorWithoutProfileDirectory(t *testing.T) {
	for _, key := range []string{"HOME", "GX_HOME", "XDG_CONFIG_HOME", "AppData", "USERPROFILE", "GX_PROVIDER", "VERCEL_OIDC_TOKEN"} {
		t.Setenv(key, "")
	}
	if _, err := os.UserConfigDir(); err == nil {
		t.Skip("platform supplies a configuration directory without the environment")
	}
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "acp", "--provider", "gateway")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1")
	var in, out, diag strings.Builder
	methods := []string{"initialize", "session/list", "session/new", "session/load", "session/resume", "session/list"}
	for i, method := range methods {
		params := map[string]any{}
		switch method {
		case "initialize":
			params["protocolVersion"] = 1
		case "session/load", "session/resume":
			params["sessionId"] = "missing"
		}
		if err := json.NewEncoder(&in).Encode(map[string]any{"jsonrpc": "2.0", "method": method, "id": i, "params": params}); err != nil {
			t.Fatal(err)
		}
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(in.String()), &out, &diag
	if err := cmd.Run(); err != nil || diag.Len() != 0 {
		t.Fatalf("gx acp: %v, stderr %q", err, diag.String())
	}
	dec := json.NewDecoder(strings.NewReader(out.String()))
	for i, method := range methods {
		var msg struct {
			ID     int
			Result struct {
				ProtocolVersion int
				Sessions        []any
			}
			Error *struct {
				Code    int
				Message string
			}
		}
		if err := dec.Decode(&msg); err != nil || msg.ID != i {
			t.Fatalf("response %d: %+v, %v", i, msg, err)
		}
		switch method {
		case "initialize":
			if msg.Error != nil || msg.Result.ProtocolVersion != 1 {
				t.Fatal(msg)
			}
		case "session/list":
			if msg.Error != nil || msg.Result.Sessions == nil || len(msg.Result.Sessions) != 0 {
				t.Fatal(msg)
			}
		default:
			if msg.Error == nil || msg.Error.Code != -32603 || msg.Error.Message != "Session store not available" {
				t.Fatal(msg)
			}
		}
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatalf("files in workspace after failed session: %v, %v", files, err)
	}
}

func TestEditorLoadsLiteralLegacySessionID(t *testing.T) {
	type obj = map[string]any
	storage, repo := t.TempDir(), testutil.Workspace(t)
	write := func(id string, updated int, history []obj) {
		t.Helper()
		dir := filepath.Join(storage, "sessions", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(obj{"schema_version": 2, "id": id, "workspace_root": repo, "created_at_ms": 1, "updated_at_ms": updated, "conversation_language": "en", "history_len": len(history), "history": history, "total_input_tokens": 7, "total_output_tokens": 4})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("last", 2, []obj{
		{"kind": "assistant", "user": obj{"text": "older question", "images": []any{}}, "assistant": "saved answer"},
		{"kind": "interrupted", "user": obj{"text": "unfinished question", "images": []any{}}, "assistant": "partial reply", "tool_call": obj{"id": "pending", "name": "read_file", "arguments_json": `{"path":"note"}`, "provider_result": nil}, "completed_tool_names": []string{"list_files"}, "terminal_reason": "cancelled"},
	})
	write("more-recent", 4, []obj{})
	factory := func(name string) *provider.Client {
		return &provider.Client{Protocol: name, Model: "fixture", Connection: &profile.ModProvider{Name: name, Protocol: "openai-chat-completions", BaseURL: "https://local.invalid"}}
	}
	opts := editorOptions(storage, "auto", true, "", nil, nil, "local", "", []string{"local"}, factory, editorLaunch{})
	for attempt := range 2 {
		func() {
			var replay []string
			call, stop := openEditorTest(t, opts, &replay)
			defer stop()
			call("initialize", obj{"protocolVersion": 1})
			list := call("session/list", obj{"cwd": repo})["result"].(obj)["sessions"].([]any)
			if len(list) != 2 || list[0].(obj)["sessionId"] != "more-recent" || list[1].(obj)["sessionId"] != "last" {
				t.Fatal(list)
			}
			loaded := call("session/load", obj{"sessionId": "last", "cwd": repo})
			if loaded["error"] != nil || !slices.Equal(replay, []string{"older question", "saved answer", "unfinished question", "partial reply", "Cancelled"}) {
				t.Fatal(loaded, replay)
			}
			if attempt == 0 {
				empty := call("session/load", obj{"sessionId": "more-recent", "cwd": repo})
				if empty["error"] != nil {
					t.Fatal(empty)
				}
			}
		}()
		if attempt == 0 {
			if err := os.RemoveAll(filepath.Join(storage, "sessions", "last")); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestEditorOpensEachWorkspaceWithItsOwnModel(t *testing.T) {
	home, first, second := t.TempDir(), t.TempDir(), t.TempDir()
	raw := fmt.Sprintf(`{"provider":"chat","models":{"chat":"global","codex":"other"},"workspaces":{%q:{"provider":"codex","codex_model":"workspace"}}}`, first)
	if err := os.WriteFile(filepath.Join(home, profile.SettingsFile), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	factory := func(name string) *provider.Client { return &provider.Client{Protocol: name} }
	opts := editorOptions(home, "ask", true, "", nil, nil, "chat", "", []string{"chat", "codex"}, factory, editorLaunch{})
	for _, tc := range []struct{ dir, name, id string }{{first, "codex", "workspace"}, {second, "chat", "global"}} {
		a, err := opts.Open(context.Background(), tc.dir, "")
		if err != nil {
			t.Fatal(err)
		}
		c := a.Provider.(*provider.Client)
		a.Session.Close()
		if c.Protocol != tc.name || c.Model != tc.id {
			t.Fatalf("workspace %s got %s %s", tc.dir, c.Protocol, c.Model)
		}
	}
}

func TestEditorReportsSessionLoadFailures(t *testing.T) {
	type obj = map[string]any
	storage, repo := t.TempDir(), testutil.Workspace(t)
	base := filepath.Join(storage, "sessions")
	for _, id := range []string{"broken", "legacychild"} {
		dir := filepath.Join(base, id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data := "{"
		if id == "legacychild" {
			data = `{"schema_version":4,"subagent_child":true}`
		}
		if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"fxchild", "badsetting", "missinglog", "missinglock", "missingprefs"} {
		dir := filepath.Join(base, "v2", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if id != "missinglock" {
			if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if id == "missinglog" {
			continue
		}
		role := "root"
		if id == "fxchild" {
			role = "child"
		}
		frame := func(prefix string) string {
			return fmt.Sprintf("%s,\"crc\":\"%08x\"}\n", prefix, crc32.Checksum([]byte(prefix), crc32.MakeTable(crc32.Castagnoli)))
		}
		log := frame(fmt.Sprintf(`{"v":1,"seq":1,"ts":1,"kind":"session_created","id":%q,"workspace":%q,"role":%q,"host":"app"`, id, repo, role))
		if id == "badsetting" {
			log += frame(`{"v":1,"seq":2,"ts":2,"kind":"set","key":"future","value":{}`)
		}
		if id == "missingprefs" {
			log += frame(fmt.Sprintf(`{"v":1,"seq":2,"ts":2,"kind":"set","key":"prefs","value":{"$blob":"%064d"}`, 0))
		}
		if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(log), 0600); err != nil {
			t.Fatal(err)
		}
	}
	factory := func(name string) *provider.Client { return &provider.Client{Protocol: name, Model: "fixture"} }
	opts := editorOptions(storage, "auto", true, "", nil, nil, "chat", "", []string{"chat"}, factory, editorLaunch{})
	var replay []string
	call, stop := openEditorTest(t, opts, &replay)
	defer stop()
	call("initialize", obj{"protocolVersion": 1})
	for _, method := range []string{"session/load", "session/resume"} {
		for _, tc := range []struct {
			id, message string
			code        float64
		}{
			{"broken", "Session could not be loaded (InvalidSessionFormat): session.json is not valid JSON", -32603},
			{"fxchild", "Subagent child sessions cannot be resumed directly", -32602},
			{"badsetting", "Session could not be loaded", -32603},
			{"missinglog", "Session could not be loaded", -32603},
			{"missinglock", "Session could not be loaded", -32603},
			{"missingprefs", "Session could not be loaded", -32603},
			{"legacychild", "Session not found", -32602},
			{"absent", "Session not found", -32602},
		} {
			response := call(method, obj{"sessionId": tc.id, "cwd": repo})
			issue, ok := response["error"].(obj)
			if !ok || issue["code"] != tc.code || issue["message"] != tc.message {
				t.Errorf("%s %s: %v", method, tc.id, response)
			}
		}
	}
}

func TestEditorTemporaryModelSelection(t *testing.T) {
	home, repo := t.TempDir(), testutil.Workspace(t)
	t.Setenv("GX_API_KEY", "fixture")
	if err := os.WriteFile(filepath.Join(home, profile.SettingsFile), []byte(`{"models":{"chat":"configured"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, tc := range []struct{ explicit, pin, want string }{
		{"", "original", "original"},
		{"", "temporary", "temporary"},
		{"chat", "", "configured"},
		{"", "", "original"},
	} {
		factory := func(name string) *provider.Client { return &provider.Client{Protocol: name, Model: tc.pin} }
		opts := editorOptions(home, "ask", true, "", nil, nil, "chat", tc.explicit, []string{"chat"}, factory, editorLaunch{modelOverride: tc.pin != ""})
		a, err := opts.Open(context.Background(), repo, id)
		if err != nil {
			t.Fatal(err)
		}
		if id == "" {
			id = a.Session.ID()
			if err := a.Session.Append(model.Message{Role: "user", Content: "saved"}); err != nil {
				t.Fatal(err)
			}
		}
		a.Session.Close()
		if got := a.Provider.(*provider.Client).Model; got != tc.want {
			t.Errorf("provider %q model %q got %q want %q", tc.explicit, tc.pin, got, tc.want)
		}
	}
}

func TestEditorGatewayStartModel(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8319")
	const paid = "deepseek/deepseek-v4.1-flash"
	for _, tc := range []struct {
		name, credits, selected, want string
		marked, hold                  bool
	}{
		{"credits", `{"token_pass":{}}`, "", paid, false, false},
		{"catalog", "", "", paid, true, true},
		{"reject fast", "", "", paid, true, true},
		{"reject effort", "", "", paid, true, true},
		{"chosen", "", "openai/chosen", "openai/chosen", true, true},
		{"saved", "", "", "openai/saved", true, true},
		{"explicit default", "", provider.GatewayDefaultModel, provider.GatewayDefaultModel, true, true},
		{"ordinary", `{"token_pass":null}`, "", provider.GatewayDefaultModel, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, root := t.TempDir(), testutil.Workspace(t)
			if tc.name == "saved" {
				if err := os.WriteFile(filepath.Join(store, "settings.json"), []byte(`{"models":{"gateway":"openai/saved"}}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			started := make(chan struct{}, 1)
			http.DefaultTransport = editorTransport(func(r *http.Request) (*http.Response, error) {
				body := fmt.Sprintf(`{"data":[{"id":"%s","type":"language","token_pass":%t,"reasoning_options":[{"type":"effort","values":["low","medium"]}]},{"id":"openai/chosen","owned_by":"openai","pricing":{"service_tiers":{"ultrafast":{"input":"1","output":"2"}}}},{"id":"openai/saved","owned_by":"openai","pricing":{"service_tiers":{"ultrafast":{"input":"1","output":"2"}}}},{"id":"google/gemini-4-neon","pricing":{"fast":{"input":"1","output":"2"}}}]}`, paid, tc.marked)
				if strings.HasSuffix(r.URL.Path, "/credits") {
					select {
					case started <- struct{}{}:
					default:
					}
					if tc.hold {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					body = tc.credits
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			factory := func(name string) *provider.Client { return &provider.Client{Protocol: name, Model: tc.selected} }
			fast, ultra := tc.want == provider.GatewayDefaultModel, tc.want != provider.GatewayDefaultModel
			effort, rejection := "", ""
			switch tc.name {
			case "reject fast":
				fast, ultra = true, false
				rejection = `Fast mode is not available for model "deepseek/deepseek-v4.1-flash"`
			case "reject effort":
				ultra, effort = false, "high"
				rejection = `Reasoning effort "high" is not available for model "deepseek/deepseek-v4.1-flash" (available: low, medium)`
			}
			opts := editorOptions(store, "auto", true, effort, &fast, &ultra, "gateway", "gateway", []string{"gateway"}, factory, editorLaunch{modelOverride: tc.selected != ""})
			var run *agent.Agent
			open := opts.Open
			opts.Open = func(ctx context.Context, dir, id string) (*agent.Agent, error) {
				var err error
				run, err = open(ctx, dir, id)
				return run, err
			}
			call, closeEditor := openEditorTest(t, opts, nil)
			defer closeEditor()
			init := call("initialize", map[string]any{"protocolVersion": 1})
			if rejection != "" {
				issue, _ := init["error"].(map[string]any)
				if issue["message"] != rejection {
					t.Fatal(init)
				}
				return
			}
			if init["error"] != nil {
				t.Fatal(init)
			}
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("initialize did not start the credit check")
			}
			before := time.Now()
			reply := call("session/new", map[string]any{"cwd": root})
			if reply["error"] != nil {
				t.Fatal(reply)
			}
			if tc.hold && time.Since(before) > time.Second {
				t.Fatal("waited for credits despite a model or catalog answer")
			}
			choices := reply["result"].(map[string]any)["configOptions"].([]any)
			if got := choices[1].(map[string]any)["currentValue"]; got != tc.want {
				t.Fatalf("selected %s, want %s", got, tc.want)
			}
			c := run.Provider.(*provider.Client)
			if c.SavedModel(run.Session) != tc.want {
				t.Fatal("model was not saved")
			}
			if tc.want != paid && (c.FastMode() != fast || c.UltrafastMode() != ultra) {
				t.Fatal("lost explicit speed preferences")
			}
			if tc.want == paid && (c.FastMode() || c.UltrafastMode()) {
				t.Fatal("Token Pass startup should use standard speed")
			}
		})
	}
}

func TestEditorSpeedInitialization(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	const catalog = `{"data":[{"id":"openai/plain"},{"id":"openai/demo","owned_by":"openai","pricing":{"fast":{},"service_tiers":{"ultrafast":{"input":"1","output":"2"}}}}]}`
	for _, tc := range []struct {
		speed, model string
		status       int
		want         string
	}{
		{"fast", "openai/plain", 200, `Fast mode is not available for model "openai/plain"`},
		{"fast", "openai/demo", 200, ""},
		{"fast", "openai/plain", 500, ""},
		{"ultrafast", "openai/plain", 200, `Ultrafast mode is not available for model "openai/plain"`},
		{"ultrafast", "openai/demo", 200, ""},
		{"ultrafast", "openai/demo", 500, "Ultrafast mode requires a verified Gateway model catalog"},
	} {
		t.Run(fmt.Sprintf("%s/%s/%d", tc.speed, tc.model, tc.status), func(t *testing.T) {
			transport := editorTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(catalog)), Header: make(http.Header)}, nil
			})
			factory := func(string) *provider.Client {
				return &provider.Client{Protocol: "gateway", Model: tc.model, HostCredentials: true, APIKey: "fixture", HTTP: &http.Client{Transport: transport}}
			}
			fast, ultra := tc.speed == "fast", tc.speed == "ultrafast"
			opts := editorOptions(t.TempDir(), "ask", true, "", &fast, &ultra, "gateway", "gateway", []string{"gateway"}, factory, editorLaunch{})
			request, stop := openEditorTest(t, opts, nil)
			defer stop()
			reply := request("initialize", map[string]any{"protocolVersion": 1})
			if tc.want == "" {
				if reply["error"] != nil {
					t.Fatal(reply)
				}
				return
			}
			issue, _ := reply["error"].(map[string]any)
			data, _ := issue["data"].(map[string]any)
			if issue["code"] != float64(-32602) || issue["message"] != tc.want || data["model"] != tc.model || data["capability"] != tc.speed || data["code"] != "LIBFX_MODEL_UNSUPPORTED_"+strings.ToUpper(tc.speed) {
				t.Fatal(issue)
			}
		})
	}
}

func TestEditorBackgroundCatalog(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, eof := range []bool{false, true} {
		t.Run(fmt.Sprintf("eof=%v", eof), func(t *testing.T) {
			started, release := make(chan struct{}, 4), make(chan struct{})
			root, store := testutil.Workspace(t), t.TempDir()
			transport := editorTransport(func(r *http.Request) (*http.Response, error) {
				started <- struct{}{}
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-release:
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"openai/demo","reasoning_options":[{"type":"effort","values":["low","high"]}]}]}`))}, nil
			})
			factory := func(string) *provider.Client {
				return &provider.Client{Protocol: "gateway", Model: "openai/demo", HostCredentials: true, APIKey: "fixture", HTTP: &http.Client{Transport: transport}}
			}
			opts := editorOptions(store, "ask", true, "", nil, nil, "gateway", "gateway", []string{"gateway"}, factory, editorLaunch{})
			request, stop := openEditorTest(t, opts, nil)
			defer stop()
			type obj = map[string]any
			if result := request("initialize", obj{"protocolVersion": 1}); result["error"] != nil {
				t.Fatal(result)
			}
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("initialize did not start catalog")
			}
			if result := request("session/list", obj{"cwd": root}); result["error"] != nil {
				t.Fatal(result)
			}
			if result := request("session/new", obj{"cwd": root, "systemPromptMode": "append"}); result["error"] == nil {
				t.Fatal("accepted invalid prompt mode")
			}
			if eof {
				return
			}
			close(release)
			result := request("session/new", obj{"cwd": root})
			if result["error"] != nil || !strings.Contains(fmt.Sprint(result), "value:high") || len(started) != 0 {
				t.Fatal(result, len(started))
			}
		})
	}
}

func TestACPHelpDocumentsFlags(t *testing.T) {
	for _, flag := range strings.Fields(acpFlags) {
		if !strings.Contains(acpHelp, "\n  "+flag+" ") {
			t.Errorf("missing option description for %s", flag)
		}
	}
}
