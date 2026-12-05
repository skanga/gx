package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReplayRequiresRecordedHandleAndCleansEphemeralFiles(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	f, err := s.NewShellReplay()
	if err != nil {
		t.Fatal(err)
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	handle := filepath.Base(path)
	if !IsShellReplay(handle) || IsShellReplay("../"+handle) {
		t.Fatal(handle)
	}
	if _, err := s.OpenShellReplay(handle); err == nil {
		t.Fatal("opened unpublished replay")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("temporary replay directory: %v", err)
	}
}
