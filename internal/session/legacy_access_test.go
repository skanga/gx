//go:build unix

package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyWritableMember(t *testing.T) {
	for _, entry := range []string{"", "events.jsonl", "session.json", "subagent", "subagent/children.json"} {
		t.Run("member/"+entry, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			t.Setenv("GX_HOME", home)
			const id = "LegacyWritable"
			dir := filepath.Join(home, "sessions", id)
			requireOK(t, os.MkdirAll(filepath.Join(dir, "subagent"), 0700))
			header, err := json.Marshal(legacyFixtureHeader(id, repo))
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
			requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
			path := filepath.Join(dir, entry)
			if entry == "subagent/children.json" {
				requireOK(t, os.WriteFile(path, []byte("untrusted"), 0600))
			}
			mode := os.FileMode(0644)
			if entry == "" || entry == "subagent" {
				mode = 0755
			}
			requireOK(t, os.Chmod(path, mode|0022))
			check := func(err error) {
				t.Helper()
				var unsafe *LegacyWriteError
				if !errors.Is(err, ErrUnsafeRecoveryPath) || !errors.As(err, &unsafe) || unsafe.entry != entry || !strings.Contains(err.Error(), `chmod -R go-w "$GX_HOME"/sessions/LegacyWritable`) {
					t.Fatal(err)
				}
			}
			_, err = Inspect(home, repo, id, 0)
			check(err)
			_, err = Recover(home, repo, id)
			check(err)
			_, err = OpenStoredID(home, repo, id)
			check(err)
			report, err := ConvertLegacySessions(home)
			requireOK(t, err)
			if report.Converted != 0 || report.Unreadable != 1 || len(report.Skipped) != 1 || !strings.Contains(report.Skipped[0].Reason, "others can write") {
				t.Fatal(report)
			}
			d, err := DiagnoseSessions(context.Background(), home, repo, true)
			requireOK(t, err)
			if len(d.Problems) != 1 || d.Problems[0].Reason != report.Skipped[0].Reason {
				t.Fatal(d.Problems)
			}
			if _, err = os.Stat(filepath.Join(dir, "session.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("created a lock in unsafe input", err)
			}
			info, err := os.Stat(path)
			requireOK(t, err)
			if info.Mode().Perm() != mode|0022 {
				t.Fatal("changed permissions", info.Mode())
			}
			requireOK(t, os.Chmod(path, mode))
			if entry == "subagent/children.json" {
				requireOK(t, os.Remove(path))
			}
			report, err = ConvertLegacySessions(home)
			requireOK(t, err)
			if report.Converted != 1 || report.Unreadable != 0 {
				t.Fatal(report)
			}
		})
	}
}

func TestLegacyWriteHintWithAliasedAncestor(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	requireOK(t, err)
	alias := filepath.Join(t.TempDir(), "alias")
	requireOK(t, os.Symlink(base, alias))
	home := filepath.Join(alias, "parent", "profile")
	requireOK(t, os.MkdirAll(home, 0700))
	t.Setenv("GX_HOME", home)
	dir := filepath.Join(base, "parent", "profile", "sessions", "LegacyWritable")
	hint := (&LegacyWriteError{dir: dir}).Error()
	if !strings.Contains(hint, `chmod -R go-w "$GX_HOME"/sessions/LegacyWritable`) {
		t.Fatal(hint)
	}
	t.Setenv("GX_HOME", t.TempDir())
	if strings.Contains((&LegacyWriteError{dir: dir}).Error(), "$GX_HOME") {
		t.Fatal("suggested changing permissions in a different profile")
	}
}

func TestLegacyWriteErrorEscapesMemberName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions", "example")
	for _, tc := range []struct{ entry, want string }{
		{"subagent/bad\x1b[31m\x07img\n", "subagent/bad\\x1b[31m\\x07img\\x0a"},
		{"subagent/file\u202e.txt", "subagent/file\\u{202e}.txt"},
		{strings.Repeat("a", 180), strings.Repeat("a", 180)},
	} {
		got := (&LegacyWriteError{dir: dir, entry: tc.entry}).Error()
		if !strings.Contains(got, "others can write "+tc.want+" in its folder") {
			t.Fatal(got)
		}
	}
}
