//go:build unix

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Inherited pipes exercise the owner in a separate process even when the
// test host prohibits binding sockets.
type pipeEnd struct {
	*os.File
	writer *os.File
}

func (p pipeEnd) Write(data []byte) (int, error)     { return p.writer.Write(data) }
func (p pipeEnd) SetWriteDeadline(t time.Time) error { return p.writer.SetWriteDeadline(t) }
func (p pipeEnd) CloseWrite() error                  { return p.writer.Close() }
func (p pipeEnd) Close() error                       { p.writer.Close(); return p.File.Close() }

func TestSharedOwnerHelper(t *testing.T) {
	if os.Getenv("GX_TEST_OWNER") != "1" {
		return
	}
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	var group sync.WaitGroup
	for _, fd := range []uintptr{3, 5} {
		syscall.CloseOnExec(int(fd))
		syscall.CloseOnExec(int(fd + 1))
		f := os.NewFile(fd, "peer")
		peer := pipeEnd{f, os.NewFile(fd+1, "reply")}
		group.Add(1)
		go func() { defer group.Done(); owner.serve(peer) }()
	}
	group.Wait()
}

func TestSharedOwnerLifecycle(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python MCP fixture")
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	life := filepath.Join(dir, "life")
	wire := filepath.Join(dir, "wire")
	env := map[string]string{"MODE": "legacy", "WIRE": wire, "EXPECTED_DIR": dir, "LIFECYCLE": life}
	started, cancelled := filepath.Join(dir, "started"), filepath.Join(dir, "cancelled")
	env["STARTED_CALL"], env["CANCELLED"] = started, cancelled
	if root := os.Getenv("SystemRoot"); root != "" {
		env["SystemRoot"] = root
	}
	a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: env}, Startup: 5 * time.Second}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSharedOwnerHelper$")
	cmd.Env = append(os.Environ(), "GX_TEST_OWNER=1")
	cmd.Stderr = os.Stderr
	var clients []pipeEnd
	for range 2 {
		input, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		reader, output, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, pipeEnd{reader, writer})
		cmd.ExtraFiles = append(cmd.ExtraFiles, input, output)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	t.Cleanup(func() {
		for _, c := range clients {
			c.Close()
		}
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	attach := func(peer pipeEnd) *connection {
		c := sharedConnection(peer, a)
		version, tools, err := c.attach()
		if err != nil || version != "2025-03-26" || !tools || c.instructions == nil || !strings.HasPrefix(*c.instructions, "Handbook") {
			t.Fatalf("attach: %s %v %v", version, tools, err)
		}
		return c
	}
	call := func(c *connection) {
		args := json.RawMessage(`{"text":"hello","count":3,"items":["x",2]}`)
		result, err := c.call("tools/call", map[string]any{"name": "echo", "arguments": args})
		if err != nil || !strings.Contains(string(result["content"]), "STDIO_ECHO_OK") {
			t.Fatalf("call: %v %v", result, err)
		}
	}
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	first := attach(clients[0])
	second := attach(clients[1])
	call(first)
	call(second)
	held := make(chan error, 1)
	go func() {
		_, err := first.call("tools/call", map[string]any{"name": "echo", "arguments": json.RawMessage(`{"hold":true}`)})
		held <- err
	}()
	waitForID := func(path string) string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if value, err := os.ReadFile(path); err == nil && len(value) > 0 {
				return string(value)
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("missing id in %s", path)
		return ""
	}
	upstreamID := waitForID(started)
	call(second)
	first.close()
	if err := <-held; err == nil {
		t.Fatal("detached peer got a successful tool reply")
	}
	if got := waitForID(cancelled); got != upstreamID {
		t.Fatalf("cancelled %s, want %s", got, upstreamID)
	}
	start := read(life)
	if strings.Count(start, "start ") != 1 || strings.Contains(start, "stop ") {
		t.Fatal(start)
	}
	call(second)
	second.close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := read(life); got != start+strings.Replace(start, "start ", "stop ", 1) {
		t.Fatal(got)
	}
	if got := read(wire); strings.Count(got, "server/discover") != 1 || strings.Count(got, "tools/call") != 5 || strings.Count(got, "notifications/cancelled") != 1 {
		t.Fatal(got)
	}
}

func TestModernConfirmationThroughSharedOwner(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python MCP fixture")
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := map[string]string{"MODE": "confirm-no", "WIRE": filepath.Join(dir, "wire"), "EXPECTED_DIR": dir}
	a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: env}, Startup: 5 * time.Second}
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	upstream, peer := net.Pipe()
	go owner.serve(upstream)
	c := sharedConnection(peer, a)
	defer c.close()
	c.forms = true
	_, _, err = c.attach()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = c.withContext(ctx, func() error {
		result, err := c.callTool(ctx, Match{Server: "fixture", wireName: "echo"}, json.RawMessage(`{"text":"hello","count":3,"items":["x",2]}`), func(context.Context, string, Form) (FormAnswer, error) {
			return FormAnswer{Action: "accept", Content: map[string]json.RawMessage{"confirmed": json.RawMessage("false")}}, nil
		})
		if err == nil && !strings.Contains(string(result["content"]), "STDIO_ECHO_OK") {
			t.Errorf("result: %v", result)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyConfirmationRoutedToCallingPeer(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python MCP fixture")
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := map[string]string{"MODE": "direct-form", "LEGACY_VERSION": "2025-11-25", "DIRECT_ACTION": "accept", "EXPECTED_DIR": dir, "WIRE": filepath.Join(dir, "wire")}
	a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: env}, Startup: 5 * time.Second}
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var clients [2]*connection
	for i := range clients {
		upstream, peer := net.Pipe()
		go owner.serve(upstream)
		c := sharedConnection(peer, a)
		defer c.close()
		c.forms = true
		if _, _, err := c.attach(); err != nil {
			t.Fatal(err)
		}
		clients[i] = c
	}
	asked := make(chan int, 2)
	releaseFirst := make(chan struct{})
	results := make(chan error, 2)
	call := func(i int) {
		results <- clients[i].withContext(ctx, func() error {
			_, err := clients[i].callTool(ctx, Match{Server: "fixture", wireName: "echo"}, json.RawMessage(`{"text":"hello","count":3,"items":["x",2]}`), func(ctx context.Context, _ string, _ Form) (FormAnswer, error) {
				asked <- i
				if i == 0 {
					select {
					case <-releaseFirst:
					case <-ctx.Done():
						return FormAnswer{}, ctx.Err()
					}
				}
				return FormAnswer{Action: "accept", Content: map[string]json.RawMessage{"choice": json.RawMessage(`"legacy-private"`)}}, nil
			})
			return err
		})
	}
	go call(0)
	select {
	case i := <-asked:
		if i != 0 {
			t.Fatal(i)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go call(1)
	select {
	case i := <-asked:
		t.Fatalf("peer %d prompted while first question pending", i)
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseFirst)
	for range clients {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case i := <-asked:
		if i != 1 {
			t.Fatal(i)
		}
	default:
		t.Fatal("second peer never received its prompt")
	}
	wire, err := os.ReadFile(env["WIRE"])
	if err != nil || strings.Count(string(wire), "server/discover\n") != 1 || strings.Count(string(wire), "direct answered\n") != 2 {
		t.Fatalf("wire %q, err %v", wire, err)
	}
}

func TestSharedOwnerForwardsRequiredURLCompletion(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python MCP fixture")
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"terminal", "editor"} {
		t.Run(name, func(t *testing.T) {
			editor := name == "editor"
			dir := t.TempDir()
			trigger := filepath.Join(dir, "urls")
			env := map[string]string{"MODE": "direct-required", "DIRECT_ACTION": "auto", "LEGACY_VERSION": "2025-11-25", "WIRE": filepath.Join(dir, "wire"), "EXPECTED_DIR": dir, "DESTINATION": "https://example.test/private", "COMPLETE_URLS": trigger}
			a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: env}, Startup: 5 * time.Second}
			owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
			up, peer := net.Pipe()
			go owner.serve(up)
			c := sharedConnection(peer, a)
			defer c.close()
			c.forms = true
			if editor {
				c.editorInput = EditorURL
			}
			if _, _, err := c.attach(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			consents := 0
			completed := make(chan string, 2)
			err = c.withContext(ctx, func() error {
				result, err := c.callTool(ctx, Match{Server: "fixture", wireName: "echo"}, json.RawMessage(`{"text":"hello","count":3,"items":["x",2]}`), func(q context.Context, _ string, f Form) (FormAnswer, error) {
					if f.Browser != nil {
						consents++
						if editor {
							if consents == 2 {
								if err := os.WriteFile(trigger, nil, 0600); err != nil {
									return FormAnswer{}, err
								}
							}
							return FormAnswer{Action: "accept", OnComplete: func() {
								completed <- f.Browser.id
								if f.Browser.id == "private-id" {
									if err := os.WriteFile(trigger+".finish", nil, 0600); err != nil {
										t.Error(err)
									}
								}
							}}, nil
						}
						return FormAnswer{Action: "accept"}, nil
					}
					if editor || !f.ConfirmBrowserCompletion || consents != 2 {
						t.Fatal("expected completion after two consents")
					}
					for _, path := range []string{trigger, trigger + ".finish"} {
						if err := os.WriteFile(path, nil, 0600); err != nil {
							t.Fatal(err)
						}
					}
					<-q.Done()
					return FormAnswer{}, q.Err()
				})
				if err == nil && !strings.Contains(string(result["content"]), "AUTHORIZED_OK") {
					t.Fatalf("unexpected result %s", result["content"])
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if editor {
				if len(completed) != 2 || <-completed != "private-id" || <-completed != "private-id#second" {
					t.Fatal("shared editor received the wrong URL completions")
				}
			}
		})
	}

}

func TestModernOwnerTranslatesCancellationID(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wire := filepath.Join(dir, "wire")
	a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: map[string]string{"MODE": "overlapping-calls", "WIRE": wire, "EXPECTED_DIR": dir}}, Startup: 5 * time.Second}
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	upstream, peer := net.Pipe()
	go owner.serve(upstream)
	c := sharedConnection(peer, a)
	defer c.close()
	if _, _, err = c.attach(); err != nil {
		t.Fatal(err)
	}
	if !c.independentCalls() {
		t.Fatal("owner did not enable per-request cancellation")
	}
	// The owner and peer assign IDs independently.
	c.nextID.Add(100)
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	progress := make(chan string, 2)
	run := func(ctx context.Context, tag string) <-chan error {
		done := make(chan error, 1)
		go func() {
			args, _ := json.Marshal(map[string]string{"tag": tag})
			ctx = WithProgress(ctx, func(note string) { progress <- tag + ": " + note })
			result, err := c.callTool(ctx, Match{wireName: "echo"}, args, nil)
			if err == nil {
				var data string
				data, err = commandData(Match{}, result, maxMessageBytes)
				if err == nil && data != tag+"\n" {
					err = fmt.Errorf("unexpected result %q", data)
				}
			}
			done <- err
		}()
		return done
	}
	firstCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	first := run(firstCtx, "first")
	second := run(ctx, "second")
	for _, tag := range []string{"first", "second"} {
		for {
			if _, err := os.Stat(wire + "." + tag); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
	}
	seen := make(map[string]bool)
	for range 2 {
		select {
		case note := <-progress:
			seen[note] = true
		case <-ctx.Done():
			t.Fatal("missing progress", seen)
		}
	}
	if !seen["first: first"] || !seen["second: second"] {
		t.Fatal("misrouted progress", seen)
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if err := <-run(ctx, "later"); err != nil {
		t.Fatal(err)
	}
}

// An idle peer can still hold the old owner entry when the next call
// reconnects. Releasing that peer must leave the replacement registered.
func TestSharedOwnerOversizeRecovery(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wire := filepath.Join(dir, "wire")
	a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: map[string]string{"MODE": "shell-call", "WIRE": wire, "EXPECTED_DIR": dir}}, Startup: 5 * time.Second}
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	attach := func() *connection {
		t.Helper()
		server, peer := net.Pipe()
		go owner.serve(server)
		c := sharedConnection(peer, a)
		if _, _, err := c.attach(); err != nil {
			c.close()
			t.Fatal(err)
		}
		return c
	}
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	idle := attach()
	first := attach()
	_, err = first.callTool(ctx, Match{wireName: "echo"}, json.RawMessage(`{"oversized":true}`), nil)
	first.close()
	if !errors.Is(err, errMessageTooLarge) {
		idle.close()
		t.Fatalf("lost size diagnostic: %v", err)
	}
	replacement := attach()
	defer replacement.close()
	idle.close()
	third := attach()
	defer third.close()
	if _, err := third.callTool(ctx, Match{wireName: "echo"}, json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(wire)
	if err != nil || strings.Count(string(log), "server/discover\n") != 2 || strings.Count(string(log), "tools/call\n") != 2 {
		t.Fatalf("unexpected requests %q (%v)", log, err)
	}
}

func TestSharedOwnerRoutesLateEditorURLToRequestingPeer(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python MCP fixture")
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	trigger := filepath.Join(dir, "complete")
	env := map[string]string{"EXPECTED_DIR": dir, "WIRE": filepath.Join(dir, "wire"), "MODE": "direct-url", "LEGACY_VERSION": "2025-11-25", "DIRECT_ACTION": "accept", "DIRECT_COMPLETE": trigger}
	a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: env}, Startup: 5 * time.Second}
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var clients [2]*connection
	for i := range clients {
		upstream, peer := net.Pipe()
		go owner.serve(upstream)
		c := sharedConnection(peer, a)
		defer c.close()
		c.forms, c.editorInput = true, EditorURL
		if _, _, err := c.attach(); err != nil {
			t.Fatal(err)
		}
		clients[i] = c
	}
	received := make(chan int, 4)
	idle := clients[0].editorURLs.reserve("legacy-private", nil)
	clients[0].editorURLs.answer(idle, func() { received <- 0 })
	c := clients[1]
	err = c.withContext(ctx, func() error {
		_, err := c.callTool(ctx, Match{Server: "fixture", wireName: "echo"}, json.RawMessage(`{"text":"hello","count":3,"items":["x",2]}`), func(_ context.Context, _ string, f Form) (FormAnswer, error) {
			if f.Browser == nil || f.Browser.id != "legacy-private" {
				return FormAnswer{}, errors.New("missing URL request")
			}
			return FormAnswer{Action: "accept", OnComplete: func() { received <- 1 }}, nil
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case who := <-received:
		t.Fatalf("early completion for peer %d", who)
	default:
	}
	if err := os.WriteFile(trigger, nil, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case who := <-received:
		if who != 1 {
			t.Fatalf("completion for peer %d", who)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// A round trip on each peer drains earlier deliveries before checking for duplicates.
	for _, client := range clients {
		if _, err := client.call("tools/list", map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case who := <-received:
		t.Fatalf("extra completion for peer %d", who)
	default:
	}
}

func TestSharedOwnerRejectsAmbiguousRequiredEditorURL(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python MCP fixture")
	}
	fixture, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := map[string]string{"MODE": "direct-required", "DIRECT_ACTION": "accept", "LEGACY_VERSION": "2025-11-25", "EXPECTED_DIR": dir, "WIRE": filepath.Join(dir, "wire"), "DESTINATION": "https://example.test/private", "REPEAT_REQUIRED": "1"}
	a := attachment{Launch: launchSpec{Path: python, Args: []string{python, fixture}, Dir: dir, Env: env}, Startup: 5 * time.Second}
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	attach := func() *connection {
		upstream, peer := net.Pipe()
		go owner.serve(upstream)
		c := sharedConnection(peer, a)
		c.editorInput, c.forms = EditorURL, true
		if _, _, err := c.attach(); err != nil {
			c.close()
			t.Fatal(err)
		}
		return c
	}
	first, second := attach(), attach()
	defer first.close()
	defer second.close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	call := func(c *connection, ask Confirmation) error {
		_, err := c.callTool(ctx, Match{Server: "fixture", wireName: "echo"}, json.RawMessage(`{"text":"hello","count":3,"items":["x",2]}`), ask)
		return err
	}
	asked := make(chan struct{})
	stopped := make(chan error, 1)
	go func() {
		stopped <- call(first, func(q context.Context, _ string, _ Form) (FormAnswer, error) {
			close(asked)
			<-q.Done()
			return FormAnswer{}, q.Err()
		})
	}()
	select {
	case <-asked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	secondErr := call(second, func(context.Context, string, Form) (FormAnswer, error) {
		return FormAnswer{}, errors.New("second peer was asked for consent to an ambiguous URL")
	})
	for _, err := range []error{secondErr, <-stopped} {
		var failure *responseError
		if !errors.As(err, &failure) || failure.Code != -32042 {
			t.Fatalf("expected original -32042 failure, got %v", err)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("waits ended only when the enclosing prompt timed out")
	}
}
