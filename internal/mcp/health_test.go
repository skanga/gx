package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDoctorDropsLateProbesBeforeStarting(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(`{"mcp":{"late":{"command":"must-not-start"},"off":{"command":"unused","enabled":false}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"local":{"command":"unused"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		remaining time.Duration
		reason    string
	}{
		{500 * time.Millisecond, "too little of doctor's 5 s limit was left to start it"},
		{-time.Second, "doctor reached its 5 s limit before it could start the check"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), tc.remaining)
		count := -1
		h, rows := CheckHealthWithProgress(ctx, home, repo, 5*time.Second, func(n int) { count = n })
		cancel()
		if count != 1 || len(rows) != 3 || len(h.Servers) != 3 {
			t.Fatalf("pending=%d rows=%+v health=%+v", count, rows, h)
		}
		for i, row := range rows {
			if h.Servers[i].Name == "late" {
				if h.Servers[i].Connection != "timed_out" || row.Status != "fail" || !strings.Contains(row.Detail, tc.reason) || row.Fix != "gx mcp show late" {
					t.Fatal(row)
				}
			} else if row.Status != "warn" || h.Servers[i].Connection != "not_checked" {
				t.Fatal(row)
			}
		}
	}
}
