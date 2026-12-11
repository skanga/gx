//go:build unix

package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFXResumeFileAccess(t *testing.T) {
	const id = "AccessRoot"
	for _, tc := range []struct {
		name, member       string
		mode               os.FileMode
		fifo, link, denied bool
	}{
		{name: "shared journal", member: "log.jsonl", mode: 0666},
		{name: "shared member in private store", member: ".", mode: 0777},
		{name: "shared lock", member: "lock", mode: 0666},
		{name: "read-only journal", member: "log.jsonl", mode: 0444, denied: true},
		{name: "read-only lock", member: "lock", mode: 0444, denied: true},
		{name: "journal fifo", member: "log.jsonl", fifo: true, denied: true},
		{name: "lock fifo", member: "lock", fifo: true, denied: true},
		{name: "journal link", member: "log.jsonl", link: true, denied: true},
		{name: "unrelated link", member: "unrelated", link: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			fxFamilyFixture(t, home, repo)(id, "root", "")
			dir := filepath.Join(home, "sessions", "v2", id)
			log := filepath.Join(dir, "log.jsonl")
			before, err := os.ReadFile(log)
			requireOK(t, err)
			path := filepath.Join(dir, tc.member)
			switch {
			case tc.fifo:
				requireOK(t, os.Remove(path))
				requireOK(t, unix.Mkfifo(path, 0600))
			case tc.link:
				if tc.member == "log.jsonl" {
					requireOK(t, os.Rename(path, path+".original"))
				}
				requireOK(t, os.Symlink("log.jsonl.original", path))
			default:
				requireOK(t, os.Chmod(path, tc.mode))
				if tc.denied {
					// A privileged account may be allowed to open a 0444 file for writing.
					if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
						f.Close()
						t.Skip("filesystem permits writing a read-only file")
					}
				}
			}
			s, err := OpenStoredID(home, repo, id)
			if tc.denied {
				if s != nil {
					s.Close()
				}
				if !errors.Is(err, os.ErrPermission) {
					t.Fatalf("expected permission denied, got %v", err)
				}
				return
			}
			requireOK(t, err)
			requireOK(t, s.Close())
			after, err := os.ReadFile(log)
			requireOK(t, err)
			if !bytes.Equal(after, before) {
				t.Fatal("import changed the source journal")
			}
		})
	}
}

func TestFXResumeInaccessibleConvertedFileMap(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id, hash = "MapRoot", "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	fxFamilyFixture(t, home, repo)(id, "root", "", `"kind":"set","key":"moved_files","value":{"map":"`+hash+`"}`)
	dir := filepath.Join(home, "sessions", "v2", id)
	requireOK(t, os.Mkdir(filepath.Join(dir, "blobs"), 0700))
	requireOK(t, os.Symlink("../log.jsonl", filepath.Join(dir, "blobs", hash)))
	s, err := OpenStoredID(home, repo, id)
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, ErrMovedFilesUnavailable) || !errors.Is(err, ErrUnsafeRecoveryPath) {
		t.Fatalf("unexpected map error: %v", err)
	}
}
