package hooks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"gx/internal/profile"
)

func TestHookDrainsDescendantPipesUntilDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX background commands")
	}
	root := t.TempDir()
	h := profile.Hook{Event: "PreToolUse", Command: `(sleep 1.2; printf '{"decision":"block"}'; printf err >&2) &`, TimeoutMS: 5000}
	stdout, stderr, err := run(context.Background(), h, root, "", nil)
	if err != nil || stdout != `{"decision":"block"}` || stderr != "err" {
		t.Fatal(stdout, stderr, err)
	}
	h.Command = "(sleep 0.4; echo orphan > marker) &"
	h.TimeoutMS = 100
	_, _, err = run(context.Background(), h, root, "", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	time.Sleep(450 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "marker")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("background hook survived deadline", err)
	}
}

func TestHookOutputLimits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses head and /dev/zero")
	}
	for _, tt := range []struct {
		cmd      string
		overflow bool
	}{
		{"head -c 65536 /dev/zero >&2", false},
		{"head -c 65537 /dev/zero >&2; sleep 8", true},
		{"head -c 1048576 /dev/zero", false},
		{"head -c 1048577 /dev/zero; sleep 8", true},
	} {
		h := profile.Hook{Event: "Stop", Command: tt.cmd, TimeoutMS: 3000}
		_, _, err := run(context.Background(), h, t.TempDir(), "", nil)
		if tt.overflow && !errors.Is(err, errHookOutputLimit) || !tt.overflow && err != nil {
			t.Fatal(tt.cmd, err)
		}
	}
}
