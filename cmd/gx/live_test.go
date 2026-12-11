package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/session"
)

func TestLiveCLITracksInteractiveOwner(t *testing.T) {
	repo, other, profile := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{repo, other} {
		if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := func(dir string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile, "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_BASE_URL=http://fixture")
		return cmd
	}
	rows := func(dir string, all bool) []session.LiveSession {
		t.Helper()
		args := []string{"sessions", "--live", "--json"}
		if all {
			args = append(args, "--all")
		}
		raw, err := command(dir, args...).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(raw))
		}
		var p struct {
			Kind     string
			Count    int
			Sessions []session.LiveSession
		}
		if err = json.Unmarshal(raw, &p); err != nil || p.Kind != "live_sessions" || len(p.Sessions) != p.Count {
			t.Fatal(string(raw), err)
		}
		return p.Sessions
	}
	holder := command(repo, "--mode", "ask")
	in, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if holder.ProcessState == nil {
			holder.Process.Kill()
			holder.Wait()
		}
	}()
	reader := bufio.NewReader(out)
	waitFor := func(token string) {
		t.Helper()
		var text strings.Builder
		for !strings.HasSuffix(text.String(), token) {
			b, err := reader.ReadByte()
			if err != nil {
				t.Fatal(err, text.String())
			}
			text.WriteByte(b)
		}
	}
	waitFor("gx> ")
	initial := rows(repo, false)
	if len(initial) != 1 || initial[0].State != "idle" || initial[0].PID != holder.Process.Pid {
		t.Fatal(initial)
	}
	if _, err := io.WriteString(in, "inspect file\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("Type session to allow this scope")
	waitFor("Allow? [y/N] ")
	if got := rows(other, false); len(got) != 0 {
		t.Fatal(got)
	}
	got := rows(other, true)
	if len(got) != 1 || got[0].ID != initial[0].ID || got[0].State != "working" || got[0].Title != "Untitled session" || got[0].Model == nil || *got[0].Model != "fixture" {
		t.Fatal(got)
	}
	if _, err := io.WriteString(in, "session\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("Verified.")
	waitFor("gx> ")
	got = rows(repo, false)
	if len(got) != 1 || got[0].State != "idle" || got[0].Title != "inspect file" {
		t.Fatal(got)
	}
	if _, err := io.WriteString(in, "/permissions\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("Session grants:")
	waitFor("read, list, search and edit files under")
	waitFor("gx> ")
	manageRule := func(command, answer, outcome string) {
		t.Helper()
		if _, err := io.WriteString(in, command+"\n"); err != nil {
			t.Fatal(err)
		}
		waitFor("Allow? [y/N] ")
		if _, err := io.WriteString(in, answer+"\n"); err != nil {
			t.Fatal(err)
		}
		waitFor(outcome)
		waitFor("gx> ")
	}
	manageRule(`/permissions remember deny shell {"command":"echo example"}`, "y", "rule updated")
	manageRule("/permissions revoke 1", "n", "change cancelled")
	// Naming a live session updates both views without sending a provider turn.
	if _, err := io.WriteString(in, "/rename 'Release checklist'\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("renamed to \"Release checklist\"")
	waitFor("gx> ")
	got = rows(repo, false)
	if len(got) != 1 || got[0].Title != "Release checklist" {
		t.Fatal(got)
	}
	if _, err := io.WriteString(in, "/new\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("Started a new session.")
	waitFor("gx> ")
	if _, err := io.WriteString(in, "/permissions\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("Session grants: (none)")
	waitFor("gx> ")
	got = rows(repo, false)
	if len(got) != 1 || got[0].ID == initial[0].ID || got[0].Title != "Untitled session" {
		t.Fatal(got)
	}
	if _, err := io.WriteString(in, "/resume "+initial[0].ID+"\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("* session resumed: Release checklist")
	waitFor("gx> ")
	got = rows(repo, false)
	if len(got) != 1 || got[0].Title != "Release checklist" || got[0].ID != initial[0].ID {
		t.Fatal(got)
	}
	if _, err := io.WriteString(in, "/permissions\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("1 deny shell.run echo example")
	waitFor("gx> ")
	manageRule("/permissions revoke 1", "yes", "rule updated")
	if _, err := io.WriteString(in, "/permissions\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("Saved rules: 0")
	waitFor("gx> ")
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	holder.Wait()
	if got := rows(repo, true); len(got) != 0 {
		t.Fatal("dead owner listed", got)
	}
}
