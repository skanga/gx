package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsLeaseReadersAndWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	writer, err := Try(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := TryShared(reader); !errors.Is(err, ErrBusy) {
		t.Fatalf("shared lock while writing: %v", err)
	}
	if held, err := Held(path); !held || err != nil {
		t.Fatalf("writer probe: %v %v", held, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := TryShared(reader); err != nil {
		t.Fatal(err)
	}
	if held, err := Held(path); held || err != nil {
		t.Fatalf("reader probe: %v %v", held, err)
	}
	if w, err := Try(path); !errors.Is(err, ErrBusy) {
		if w != nil {
			w.Close()
		}
		t.Fatalf("writer during read: %v", err)
	}
}
