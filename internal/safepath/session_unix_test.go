//go:build unix || js

package safepath

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenSessionFileDuringReplacement(t *testing.T) {
	for _, mode := range []string{"save", "logout", "repeated save"} {
		t.Run(mode, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "session")
			if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			opens := 0
			f, err := openSessionFile(path, func(path string, directory bool) (*os.File, error) {
				opens++
				f, err := Open(path, directory)
				if err != nil {
					return nil, err
				}
				if opens == 1 || mode == "repeated save" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if mode != "logout" {
						if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				return f, nil
			})
			switch mode {
			case "logout":
				if !errors.Is(err, os.ErrNotExist) || f != nil {
					t.Fatalf("expected removed record, got %v", err)
				}
			case "repeated save":
				if err == nil || f != nil || opens != 3 {
					t.Fatalf("opens=%d err=%v", opens, err)
				}
			case "save":
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				data, err := io.ReadAll(f)
				if err != nil || string(data) != "new" || opens != 2 {
					t.Fatal("read stale credential record", err)
				}
			}
		})
	}
}
