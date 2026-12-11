package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReplaceSnapshotWhileExternalReaderFinishes(t *testing.T) {
	dir := t.TempDir()
	before, after := filepath.Join(dir, "saved.json"), filepath.Join(dir, "pending")
	for path, data := range map[string]string{before: "old", after: "new"} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := os.Open(before)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	// os.Open on Windows omits FILE_SHARE_DELETE, as external readers may.
	timer := time.AfterFunc(50*time.Millisecond, func() { reader.Close() })
	defer timer.Stop()
	if err := replaceSnapshot(after, before); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(before)
	if err != nil || string(data) != "new" {
		t.Fatal(string(data), err)
	}
}
