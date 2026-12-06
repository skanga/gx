package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestQuietSnapshots(t *testing.T) {
	t.Setenv("GX_TEST_SHELL_QUIET_NOTICE_MS", "150")
	now := time.Now()
	j := &shellJob{launched: now, lastOutput: now, quietLimit: quietLimit(), done: make(chan struct{}), started: make(chan struct{})}
	var jobs shellJobs
	snapshot := func(wait time.Duration) map[string]any {
		t.Helper()
		raw, err := jobs.collect(context.Background(), &Action{workspace: &Workspace{}, shell: ShellRun{Yield: wait}}, j, nil, false)
		var r map[string]any
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil {
			t.Fatal(raw, err)
		}
		return r
	}
	first := snapshot(0)
	if first["running_ms"] != first["quiet_ms"] || first["quiet_notice"] != nil {
		t.Fatal(first)
	}
	start := time.Now()
	next := snapshot(220 * time.Millisecond)
	if time.Since(start) < 220*time.Millisecond || next["quiet_notice"] == nil || next["running_ms"] != next["quiet_ms"] {
		t.Fatal(next)
	}
	j.Write([]byte("progress"))
	fresh := snapshot(0)
	if fresh["quiet_notice"] != nil || fresh["quiet_ms"].(float64) >= fresh["running_ms"].(float64) {
		t.Fatal(fresh)
	}
	j.tty = true
	terminal := snapshot(0)
	if terminal["quiet_ms"] != nil || terminal["running_ms"] != nil {
		t.Fatal(terminal)
	}
	close(j.done)
	finished := snapshot(0)
	if finished["quiet_ms"] != nil || finished["quiet_notice"] != nil {
		t.Fatal(finished)
	}
}
func TestQuietActivityNotice(t *testing.T) {
	base := shellActivity{cpu: time.Second, writes: 4096}
	for _, tc := range []struct {
		sample shellActivity
		want   string
	}{
		{shellActivity{}, "still working or has hung"},
		{shellActivity{cpu: base.cpu + 9*time.Millisecond}, "still working or has hung"},
		{shellActivity{cpu: base.cpu + 10*time.Millisecond}, "still active (using CPU)"},
		{shellActivity{writes: 4097}, "still active (writing files)"},
		{shellActivity{cpu: 2 * time.Second, writes: 8192}, "still active (using CPU and writing files)"},
	} {
		if got := quietNotice(125*time.Second, base, tc.sample); !strings.HasPrefix(got, "No output for 2 min") || !strings.Contains(got, tc.want) {
			t.Fatal(got)
		}
	}
}

func TestShellQuietLimit(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 2 * time.Minute}, {"garbage", 2 * time.Minute}, {"99", 2 * time.Minute}, {"120001", 2 * time.Minute}, {"100", 100 * time.Millisecond}, {"1500", 1500 * time.Millisecond},
	} {
		t.Setenv("GX_TEST_SHELL_QUIET_NOTICE_MS", tc.value)
		if got := quietLimit(); got != tc.want {
			t.Errorf("%q: got %v, want %v", tc.value, got, tc.want)
		}
	}
}
