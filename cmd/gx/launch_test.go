package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLaunchArguments(t *testing.T) {
	for _, tc := range []struct {
		args              []string
		prompt, model, id string
		resume            bool
	}{
		{[]string{"--model=a", "fix it", "--model", "b"}, "fix it", "b", "", false},
		{[]string{"--", "-p is a flag?"}, "-p is a flag?", "", "", false},
		{[]string{"--continue", "fix it"}, "fix it", "", "", true},
		{[]string{"-r", "session.123", "fix it", "--model=b"}, "fix it", "b", "session.123", true},
		{[]string{"--resume=last", "fix it"}, "fix it", "", "last", true},
	} {
		cli := flag.NewFlagSet("gx", flag.ContinueOnError)
		model := cli.String("model", "", "")
		got, command, err := (commandCatalog{}).parseLaunch(cli, tc.args)
		if err != nil || command != nil || got.prompt != tc.prompt || got.resume != tc.resume || got.resumeID != tc.id || *model != tc.model {
			t.Fatalf("%q: got %+v, %v, model %q, err %v", tc.args, got, command, *model, err)
		}
	}
	for _, args := range [][]string{{"fix", "it"}, {"  "}, {"-r", "id", "one", "two"}, {"--bad"}} {
		if _, _, err := (commandCatalog{}).parseLaunch(flag.NewFlagSet("gx", flag.ContinueOnError), args); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
}

func TestInteractiveResumeRejectsForeignFolderBeforeProviderSetup(t *testing.T) {
	folder := t.TempDir()
	for _, args := range [][]string{
		{"--provider", "codex", "--resume", folder},
		{"--provider", "absent", "session", "resume", folder},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODEL=", "GX_HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), folder+" is not a session folder in this profile") {
			t.Fatalf("%q: %v, %s", args, err, out)
		}
	}
}

func TestSessionResumeAcceptsFastOverride(t *testing.T) {
	cli := flag.NewFlagSet("gx", flag.ContinueOnError)
	fast := cli.Bool("fast", false, "")
	_, command, err := (commandCatalog{}).parseLaunch(cli, []string{"session", "resume", "last", "--fast"})
	if err != nil || !*fast || strings.Join(command, " ") != "session resume last" {
		t.Fatal(command, *fast, err)
	}
}

func TestInteractiveLaunchAndContinue(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	profile := t.TempDir()
	for _, resume := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		args := []string{"-test.run=^TestAskProcess$", "--"}
		if resume {
			args = append(args, "-c")
		}
		args = append(args, "inspect file", "--model", "fixture")
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODE=auto", "GX_HOME="+profile, "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(stdout)
		var transcript strings.Builder
		for {
			line, err := reader.ReadString('\n')
			transcript.WriteString(line)
			if err != nil {
				t.Fatalf("startup: %s (%v)", transcript.String(), err)
			}
			// A resumed session also displays the previous reply.
			want := 1
			if resume {
				want = 2
			}
			if strings.Count(transcript.String(), "Verified.") == want {
				break
			}
		}
		output := transcript.String()
		notice := strings.Index(output, "* session resumed: inspect file\n")
		if resume && (notice < 0 || notice > strings.Index(output, "Verified.")) || !resume && notice >= 0 {
			t.Fatalf("unexpected resume notice (resume=%v): %s", resume, output)
		}
		if _, err = reader.ReadString('>'); err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(stdin, "/quit\n"); err != nil {
			t.Fatal(err)
		}
		stdin.Close()
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAskCommandAfterContextLimit(t *testing.T) {
	cli := flag.NewFlagSet("gx", flag.ContinueOnError)
	cli.String("context-limit", "", "")
	cli.String("model", "", "")
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"--context-limit", "project_instruction_file_bytes=0", "ask", "explain"}, 2},
		{[]string{"--context-limit=project_instructions_total_bytes=off", "ask"}, 1},
		{[]string{"--model", "ask", "hello"}, -1},
		{[]string{"--", "ask"}, -1},
	} {
		if got := askCommandIndex(cli, tc.args); got != tc.want {
			t.Errorf("%v: got %d want %d", tc.args, got, tc.want)
		}
	}
}

func TestResumeTargetAndUsage(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		id      string
		command string
		hint    string
	}{
		{args: []string{"--resume=  last\t"}, id: "last"},
		{args: []string{"-r", " session-id "}, id: "session-id"},
		{args: []string{"session", "resume", " -session "}, command: "session resume -session"},
		{args: []string{"session", "resume", "-session"}, command: "session resume -session"},
		{args: []string{"session", "resume", "--fast"}, command: "session resume"},
		{args: []string{"--resume", "  "}, hint: resumeUsage},
		{args: []string{"session", "resume", ""}, hint: resumeUsage},
		{args: []string{"session", "resume", "last", "another"}, hint: resumeUsage},
		{args: []string{"session", "resume", "--fast", "last"}, hint: resumeUsage},
		{args: []string{"--continue", "one", "two"}, hint: resumeUsage},
		{args: []string{"resume", "last"}, hint: "gx resume was removed"},
		{args: []string{"--resume-last", "ignored"}, hint: "use gx --resume last"},
		{args: []string{"--resume-session.123"}, hint: "use gx --resume <id>"},
		{args: []string{"session", "resume", "--resume", "--last"}, hint: "use gx session resume last"},
		{args: []string{"session", "resume", "--id", "id"}, hint: "use gx session resume <id>"},
		{args: []string{"--continue", "--resume", "last"}, hint: "unknown flag --resume"},
		{args: []string{"setup"}, hint: "use gx login vercel --api-key"},
	} {
		cli := flag.NewFlagSet("gx", flag.ContinueOnError)
		cli.Bool("fast", false, "")
		got, cmd, err := (commandCatalog{}).parseLaunch(cli, tc.args)
		if tc.hint != "" {
			var usage *usageError
			if !errors.As(err, &usage) || !strings.Contains(err.Error(), tc.hint) {
				t.Errorf("%q: %v", tc.args, err)
			}
		} else if err != nil || got.resumeID != tc.id || strings.Join(cmd, " ") != tc.command {
			t.Errorf("%q: %#v %v %v", tc.args, got, cmd, err)
		}
	}
}
