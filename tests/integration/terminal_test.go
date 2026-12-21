package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

var instrumentCLI bool

// Corresponds to fx's tui-interrupt-recovery, tui-resume and session-recovery tests.
// gx owns its session format and shell command names.
func TestTerminalWorkflow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this harness requires a POSIX pseudoterminal")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("Python 3 is required for terminal integration tests")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "workflow.py", root, t.TempDir())
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1", "GX_TEST_SKIP_ONBOARDING=1")
	if instrumentCLI {
		cmd.Env = append(cmd.Env, "GX_FIXTURE_RACE=1")
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
}
