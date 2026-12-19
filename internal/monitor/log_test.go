package monitor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogRotation(t *testing.T) {
	root := t.TempDir()
	d := NewLogDirectory(root, "session-1")
	log := d.Output("shell-1")
	defer log.Close()
	for _, text := range []string{strings.Repeat("x", rotateBytes), strings.Repeat("y", rotateBytes), "last\xff\x00\n"} {
		if err := log.Append(text); err != nil {
			t.Fatal(err)
		}
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{log.Path(): "last\xff\x00\n", log.Path() + ".1": strings.Repeat("y", rotateBytes)} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("log %s: %d bytes, %v", path, len(got), err)
		}
	}
	if err := d.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(log.Path())); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestMonitorLogRejectsRedirectedDirectory(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(root, "monitors")); err != nil {
		t.Skip(err)
	}
	d := NewLogDirectory(root, "session-1")
	log := d.Output("shell-1")
	if err := log.Append("output"); err == nil {
		t.Fatal("wrote through symlink")
	}
	if err := d.Remove(); err == nil {
		t.Fatal("accepted symlink during cleanup")
	}
	if files, err := os.ReadDir(target); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestQuietMonitorOutputPath(t *testing.T) {
	root := t.TempDir()
	dir := NewLogDirectory(root, "session-1")
	log := dir.Output("shell-1")
	want := filepath.Join(dir.root, "session-1", "shell-1.log")
	if log.Path() != want {
		t.Fatalf("quiet monitor path %q, want %q", log.Path(), want)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatalf("lookup created a file: %v", err)
	}
}
