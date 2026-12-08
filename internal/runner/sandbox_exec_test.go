package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testRemoteRun() builtinRun {
	return builtinRun{flags: map[string]string{"--grace-ms": "800", "--root": "/w/repo", "--cwd": "/w/repo/pkg", "--timeout-ms": "2000"}, env: []string{"GX_RUN_FIXTURE"}, command: "go test ./..."}
}

func TestCommandReplayAfterDisconnect(t *testing.T) {
	t.Setenv("GX_RUN_FIXTURE", "selected")
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	var requests []string
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		var reply string
		switch len(requests) {
		case 1:
			var b struct {
				Args         []string
				Command, Cwd string
				Env          map[string]string
				Wait, Logs   bool
				Timeout      int
			}
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				return nil, err
			}
			if !reflect.DeepEqual(b.Args, []string{"-c", sandboxWrapper, "fx", "/w/repo/.git/fx-stamp-0123456789abcdef", "/w/repo/pkg", "go test ./..."}) || b.Command != "bash" || b.Cwd != "/w/repo" || !reflect.DeepEqual(b.Env, map[string]string{"GX_RUN_FIXTURE": "selected"}) || !b.Wait || !b.Logs || b.Timeout != 2800 {
				t.Errorf("unexpected command body: %+v", b)
			}
			reply = "{\"command\":{\"id\":\"c\"}}\n{\"stream\":\"stdout\",\"data\":\"abc\"}\n{\"stream\":\"stderr\",\"data\":\"xy\"}\n"
		case 2:
			reply = "{\"stream\":\"stdout\",\"data\":\"a\"}\n{\"stream\":\"stderr\",\"data\":\"xyz\"}\n{\"stream\":\"stdout\",\"data\":\"bcdef\"}\n"
		case 3:
			reply = `{"command":{"exitCode":7}}`
		default:
			t.Errorf("unexpected extra request")
			return nil, errors.New("unexpected request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	var out, stderr strings.Builder
	s := persistentSandbox{team: "t"}
	res, err := s.executeCommand(context.Background(), sandboxSession{ID: "s"}, testRemoteRun(), "0123456789abcdef", &out, &stderr)
	p := "/v2/sandboxes/sessions/s/cmd"
	if err != nil || res.Code != 7 || !res.Confirmed || res.ID != "c" || out.String() != "abcdef" || stderr.String() != "xyz" || !reflect.DeepEqual(requests, []string{"POST " + p + "?teamId=t", "GET " + p + "/c/logs?teamId=t", "GET " + p + "/c?wait=true&teamId=t"}) {
		t.Fatalf("res=%+v err=%v out=%q stderr=%q calls=%v", res, err, out.String(), stderr.String(), requests)
	}
}

func TestCommandInterrupt(t *testing.T) {
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer writer.Close()
	var signals []int
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/kill") {
			var body struct{ Signal int }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			signals = append(signals, body.Signal)
			if body.Signal == 9 {
				_, _ = io.WriteString(writer, "{\"command\":{\"id\":\"c\",\"exitCode\":137}}\n")
				writer.Close()
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return nil, err
		}
		go func() { _, _ = io.WriteString(writer, "{\"command\":{\"id\":\"c\"}}\n"); cancel() }()
		return &http.Response{StatusCode: 200, Body: reader}, nil
	})
	res, err := (persistentSandbox{team: "t"}).executeCommand(ctx, sandboxSession{ID: "s"}, testRemoteRun(), "0123456789abcdef", io.Discard, io.Discard)
	if !errors.Is(err, context.Canceled) || res.Code != 143 || !res.Confirmed || !reflect.DeepEqual(signals, []int{15, 9}) {
		t.Fatalf("res=%+v err=%v signals=%v", res, err, signals)
	}
}

func TestRemoteCommandUnknownID(t *testing.T) {
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	calls := 0
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"command":{"id":"..","exitCode":0}}`))}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := (persistentSandbox{}).executeCommand(ctx, sandboxSession{ID: "s"}, testRemoteRun(), "0123456789abcdef", io.Discard, io.Discard)
	if !errors.Is(err, errUnknownExit) || res.Code != 255 || res.ID != "" || calls != 1 {
		t.Fatalf("res=%+v err=%v requests=%d", res, err, calls)
	}
	cancel()
	res, err = (persistentSandbox{}).executeCommand(ctx, sandboxSession{ID: "s"}, testRemoteRun(), "0123456789abcdef", io.Discard, io.Discard)
	if !errors.Is(err, context.Canceled) || res.Code != 143 || calls != 1 {
		t.Fatalf("cancelled res=%+v err=%v requests=%d", res, err, calls)
	}
}

// Execute exactly the argv sent to the sandbox in a disposable checkout.
func TestRemoteCommandWrapperRunsFailingTest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the sandbox wrapper runs on Linux")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	root := t.TempDir()
	sub := filepath.Join(root, "pkg with spaces")
	for _, dir := range []string{filepath.Join(root, ".git"), sub} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const id = "0123456789abcdef"
	for name, data := range map[string]string{
		"pkg with spaces/go.mod":      "module fixture\n\ngo 1.23\n",
		"pkg with spaces/add_test.go": "package fixture\nimport \"testing\"\nfunc TestAdd(t *testing.T){t.Fatal(\"fixture failed\")}\n",
		"old file":                    "gone",
		".git/fx-delete-" + id:        "old file\x00",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := testRemoteRun()
	run.flags["--root"] = root
	run.flags["--cwd"] = sub
	b, _, err := run.commandBody(id)
	if err != nil {
		t.Fatal(err)
	}
	var body struct{ Args []string }
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, body.Args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "fixture failed") {
		t.Fatalf("exit=%v output=%s", err, out)
	}
	for _, file := range []string{"old file", ".git/fx-delete-" + id} {
		if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
			t.Fatalf("%s: %v", file, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".git/fx-stamp-"+id)); err != nil {
		t.Fatal(err)
	}
}

func TestStreamingCommandExtendsSession(t *testing.T) {
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	var calls int
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.RequestURI() != "/v2/sandboxes/sessions/s/extend-timeout?teamId=t" || string(body) != `{"duration":1800000}` {
			t.Errorf("unexpected extension %s %s", r.URL, body)
		}
		calls++
		status := 500
		if calls == 2 {
			status = 410
		}
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ids := make(chan string, 1)
	ids <- "c"
	res := (persistentSandbox{}).watchCommand(ctx, readCtx, cancel, "/v2/sandboxes/sessions/s/cmd", "teamId=t", ids, 800, time.Millisecond)
	if calls != 2 || !isSandboxStatus(res.gone, 410) || res.warning != "HTTP 500" || readCtx.Err() == nil {
		t.Fatalf("calls=%d result=%+v", calls, res)
	}
}

func TestInterruptedBeforeRequestBody(t *testing.T) {
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
			t.Fatal("connection was not cancelled")
		}
		b, err := io.ReadAll(r.Body)
		if len(b) != 0 || !errors.Is(err, errStoppedBeforeSend) {
			t.Fatal("cancelled request released its command")
		}
		return nil, r.Context().Err()
	})
	res, err := (persistentSandbox{}).executeCommand(ctx, sandboxSession{ID: "s"}, testRemoteRun(), "0123456789abcdef", io.Discard, io.Discard)
	if res.Code != 143 || !errors.Is(err, errStoppedBeforeSend) {
		t.Fatal(res, err)
	}
}
