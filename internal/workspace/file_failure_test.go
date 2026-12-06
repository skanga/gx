package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"gx/internal/model"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestFilesystemFailureResult(t *testing.T) {
	for _, tool := range []string{"read_file", "glob_files", "grep_files"} {
		for _, tc := range []struct {
			cause error
			code  string
		}{{syscall.EACCES, "AccessDenied"}, {syscall.EPERM, "PermissionDenied"}} {
			cause := &os.PathError{Op: "open", Path: "/tmp/private", Err: tc.cause}
			err := fileFailure(tool, "/tmp/API_KEY=hidden", cause)
			if !errors.Is(err, cause) || strings.Contains(err.Error(), "hidden") {
				t.Fatal(err)
			}
			var d FileToolFailure
			if e := json.Unmarshal([]byte(err.Error()), &d); e != nil {
				t.Fatal(e)
			}
			if f := d.Diagnostic; f.Type != "tool_execution_failed" || f.Tool != tool || f.Details.Code != tc.code || f.Details.Field != "" || !strings.Contains(f.Suggestion, "operating system") {
				t.Fatal(f)
			}
		}
	}
	if e := fileFailure("read_file", "do-not-expose", errPrivateFile); e != errPrivateFile {
		t.Fatal(e)
	}
	if got := FileFailureSummary("read_file", "open /repo/old: no such file or directory", "old"); got != "Path not found: old" {
		t.Fatal(got)
	}
}

func TestDeniedFilesystemTargets(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "locked/file.txt", "private")
	file := filepath.Join(w.Root, "locked", "file.txt")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	probe, err := os.Open(file)
	if err == nil {
		probe.Close()
		t.Skip("account can read mode-zero files")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	for _, tc := range []struct{ tool, args string }{
		{"read_file", `{"path":"locked/file.txt"}`},
		{"grep_files", `{"path":"locked/file.txt","pattern":"private"}`},
		{"glob_files", `{"path":"locked","pattern":"*"}`},
	} {
		if tc.tool == "glob_files" {
			dir := filepath.Dir(file)
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(dir, 0700) })
		}
		a, err := w.Prepare(context.Background(), model.Call{Name: tc.tool, Arguments: tc.args})
		if err == nil {
			_, err = a.Execute(context.Background())
		}
		var failure *FileToolFailure
		if !errors.As(err, &failure) || failure.Diagnostic.Tool != tc.tool || !errors.Is(err, os.ErrPermission) {
			t.Errorf("%s: %v", tc.tool, err)
		}
	}
}
