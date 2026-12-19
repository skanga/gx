package profile

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gx/internal/filelock"
)

func TestStatusLineEditWaitsForSettingsWriter(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, SettingsFile)
	held, err := filelock.Try(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	done := make(chan error, 1)
	go func() {
		enabled := true
		_, err := SetStatusLine(root, "session", &enabled)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("settings edit returned while writer held the lock: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if err := os.WriteFile(path, []byte(`{"status_line":{"context":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	flags, err := StatusLine(root, t.TempDir())
	if err != nil || !flags["context"] || !flags["session"] {
		t.Fatalf("lost settings update: %v, %v", flags, err)
	}
}
