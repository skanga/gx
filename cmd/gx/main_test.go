package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "nested", "package")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := repositoryRoot(sub); got != root {
		t.Fatalf("workspace %q, want %q", got, root)
	}
}

func TestHelpOutput(t *testing.T) {
	var guide string
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"--provider", "chat", "--help"}, {"ask", "--help"}, {"--resume", "--help"}, {"--unknown-option"}} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir())
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if args[0] == "--unknown-option" {
			if err == nil || len(out) != 0 || !strings.Contains(stderr.String(), "unknown flag") {
				t.Fatalf("%v: %v stdout=%q stderr=%q", args, err, out, stderr.String())
			}
			continue
		}
		if err != nil || stderr.Len() != 0 {
			t.Fatalf("%v: %v stderr=%s", args, err, &stderr)
		}
		switch args[0] {
		case "ask":
			if !bytes.Contains(out, []byte("--stream-events")) || bytes.Contains(out, []byte(rootGuide)) {
				t.Fatalf("unexpected ask help: %s", out)
			}
		case "--resume":
			if string(out) != resumeHelp+"\n" {
				t.Fatalf("unexpected resume help: %s", out)
			}
		default:
			if guide == "" {
				guide = string(out)
			}
			if string(out) != guide || !strings.Contains(guide, "session fork") || !strings.Contains(guide, "--provider") || !strings.Contains(guide, "Examples:") {
				t.Fatalf("unexpected root help for %v: %s", args, out)
			}
		}
	}
}
