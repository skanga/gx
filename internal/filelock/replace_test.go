package filelock

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Run a copy so the test never overwrites the test runner itself.
func TestReplaceRunningExecutable(t *testing.T) {
	if len(os.Args) > 1 && os.Args[len(os.Args)-1] == "replace-running-fixture" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "test gx")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "gx.exe")
	if err = os.WriteFile(path, data, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "staged"), []byte("new version"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, "-test.run=^TestReplaceRunningExecutable$", "replace-running-fixture")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		input.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	if err = ReplacePath(filepath.Join(dir, "staged"), path); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new version" {
		t.Fatal("replacement unavailable", err)
	}
}
