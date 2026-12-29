package main

import (
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTypoCLI(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"sesions", "--json"}, "unknown command sesions (did you mean sessions?)"},
		{[]string{"version"}, "unknown command version (did you mean --version?)"},
		{[]string{"continue"}, "unknown command continue (did you mean --continue?)"},
		{[]string{"fix this", "--help"}, "unknown flag --help"},
		{[]string{"mods", "-h"}, "unknown flag -h"},
		{[]string{"--verison"}, "unknown flag --verison (did you mean --version?)"},
		{[]string{"fix it", "--providre=chat"}, "unknown flag --providre (did you mean --provider?)"},
		{[]string{"ask", "--model"}, "--model needs a value"},
		{[]string{"ask", "--effort", "bad!"}, "invalid value for --effort: bad!"},
		{[]string{"ask", "--provider-order", ","}, "invalid value for --provider-order: ,"},
		{[]string{"ask", "--streem-events", "hello"}, "unknown flag --streem-events (did you mean --stream-events?)"},
		{[]string{"session", "--jsno"}, "unknown flag --jsno (did you mean --json?)"},
		{[]string{"completion", "bsh"}, "unknown shell bsh; choose bash, zsh, or fish"},
		{[]string{"--print=hello"}, `--print isn't a gx flag; to run one request and exit, use gx ask "hello"`},
		{[]string{"-p", "fix the bug"}, `-p isn't a gx flag; to run one request and exit, use gx ask "fix the bug"`},
		{[]string{"--print"}, `--print isn't a gx flag; to run one request and exit, use gx ask "<prompt>"`},
		{[]string{"--print", "--fast"}, `--print isn't a gx flag; to run one request and exit, use gx ask "<prompt>"`},
		{[]string{"fix", "the", "login", "bug"}, `put the prompt in quotes: gx "fix the login bug"`},
		{[]string{"--fast", "fix", "it", "--model", "m", "now"}, `put the prompt in quotes: gx "fix it now"`},
		{[]string{"fix", "--", "--foo"}, `put the prompt in quotes: gx "fix --foo"`},
		{[]string{"fix", "a\nb"}, `put the prompt in quotes: gx "fix a\nb"`},
		{[]string{" "}, "the prompt is empty"},
		{[]string{"replayy"}, "unknown command replayy (did you mean replay?)"},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile)
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		want := "gx: " + tc.want + "\n"
		if strings.HasPrefix(tc.want, "unknown flag") && tc.args[0] != "ask" && tc.args[0] != "session" {
			want += globalLaunchUsage + "\n"
		} else if tc.args[0] == "ask" {
			want = "gx ask: " + tc.want + "\nusage: " + askUsage + "\n"
		} else if tc.args[0] == "completion" {
			want = "gx completion: " + tc.want + "\nusage: " + completionUsage + "\n"
		} else if tc.args[0] == "session" {
			want = "gx session: " + tc.want + "\nusage: " + sessionUsage + "\n"
		}
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || string(output) != want {
			t.Fatalf("%q: %v %q", tc.args, err, output)
		}
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatal("diagnostics created profile", err)
	}
}

func TestSimilarPromptRemainsReachable(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"add"}, "add"}, {[]string{"wat"}, "wat"},
		{[]string{"fix the login bug"}, "fix the login bug"},
		{[]string{"--", "sesions"}, "sesions"},
		{[]string{"--continue", "sesions"}, "sesions"},
	} {
		launch, _, err := (commandCatalog{}).parseLaunch(flag.NewFlagSet("gx", flag.ContinueOnError), tc.args)
		if err != nil || launch.prompt != tc.want {
			t.Fatal(tc, launch, err)
		}
	}
	if got := nearestName("modle", []string{"mode", "model", "modules"}, 2); got != "mode" {
		t.Fatal(got)
	}
	if got := nearestName(strings.Repeat("x", 65), []string{strings.Repeat("x", 64)}, 2); got != "" {
		t.Fatal(got)
	}
}
