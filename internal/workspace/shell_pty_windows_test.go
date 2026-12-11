package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"gx/internal/model"
)

func TestWindowsTTYChild(t *testing.T) {
	if os.Getenv("GX_TEST_TTY_CHILD") != "1" {
		return
	}
	var mode uint32
	for _, h := range []windows.Handle{windows.Stdin, windows.Stdout, windows.Stderr} {
		if err := windows.GetConsoleMode(h, &mode); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Println("waiting for input")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("received [%s] from %s\n", strings.TrimRight(line, "\r\n"), os.Getenv("AI_AGENT"))
	os.Exit(23)
}

func TestWindowsShellTTY(t *testing.T) {
	if !supportsShellTTY {
		t.Skip("requires ConPTY")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_TEST_TTY_CHILD", "1")
	t.Setenv("GX_TEST_TTY_EXE", exe)
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	type result struct {
		SessionID              string `json:"session_id"`
		ExitCode               *int   `json:"exit_code"`
		Output, Backend, State string
		Accepted               int `json:"accepted_bytes"`
	}
	call := func(args map[string]any) result {
		t.Helper()
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		a, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: string(b)})
		if err != nil {
			t.Fatal(err)
		}
		out, err := a.Execute(ctx)
		var r result
		if err != nil || json.Unmarshal([]byte(out), &r) != nil {
			t.Fatalf("%s: %v", out, err)
		}
		return r
	}
	const command = `"%GX_TEST_TTY_EXE%" -test.run=TestWindowsTTYChild$`
	r := call(map[string]any{"command": command, "tty": true, "yield_time_ms": 0})
	id := r.SessionID
	if id == "" || r.Backend != "tty" {
		t.Fatal(r)
	}
	var prompt strings.Builder
	prompt.WriteString(r.Output)
	for !strings.Contains(prompt.String(), "waiting for input") && r.State == "running" && ctx.Err() == nil {
		r = call(map[string]any{"session_id": id, "yield_time_ms": 250})
		prompt.WriteString(r.Output)
	}
	if !strings.Contains(prompt.String(), "waiting for input") {
		t.Fatalf("missing terminal prompt: %s", prompt.String())
	}
	reply := "hello\n"
	r = call(map[string]any{"session_id": id, "chars": reply, "yield_time_ms": 500})
	var output strings.Builder
	output.WriteString(r.Output)
	if r.Accepted != len(reply) {
		t.Fatal(r)
	}
	for r.State == "running" && ctx.Err() == nil {
		r = call(map[string]any{"session_id": id, "yield_time_ms": 500})
		output.WriteString(r.Output)
	}
	if r.ExitCode == nil || *r.ExitCode != 23 || !strings.Contains(output.String(), "received [hello] from gx") {
		t.Fatalf("%+v: %s", r, output.String())
	}
	r = call(map[string]any{"command": command, "tty": true, "yield_time_ms": 0})
	if r.SessionID == "" {
		t.Fatal(r)
	}
	r = call(map[string]any{"action": "stop", "session_id": r.SessionID, "force": true})
	if r.State != "stopped" {
		t.Fatal(r)
	}
}
