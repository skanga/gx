package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/runner"
)

func TestSandboxPermissionCommand(t *testing.T) {
	w := testWorkspace(t)
	storage := filepath.Dir(w.hookTrustPath)
	if err := os.Mkdir(filepath.Join(storage, "sandbox"), 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{Provider: []string{exe}}
	const command = "echo same-command"
	call := func(target, cwd string) (*Action, error) {
		args, err := json.Marshal(map[string]string{"action": "run", "command": command, "runner": target, "cwd": cwd})
		if err != nil {
			t.Fatal(err)
		}
		return w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: string(args)})
	}
	if _, err := call("remote", w.Root); err == nil {
		t.Fatal("accepted a runner while sandbox execution was off")
	}
	w.sandbox = &cfg
	local, err := call("local", w.Root)
	if err != nil {
		t.Fatal(err)
	}
	localKey, _, _ := local.PermissionCommand()
	for _, tc := range []struct{ rule, prefix string }{
		{"remote", "@fx-placement:remote:provider:"}, {"isolated", "@fx-placement:isolated/default:provider:"},
		{"isolated:media", "@fx-placement:isolated/media:provider:"},
	} {
		cfg.Rules = []runner.Rule{{Command: "*", Runner: tc.rule}}
		a, err := call("remote", w.Root)
		if err != nil {
			t.Fatal(err)
		}
		id, execution, ok := a.PermissionCommand()
		if !ok || id != tc.prefix+command || id == localKey || execution != "foreground" {
			t.Fatalf("unexpected permission identity %q %q %v", id, execution, ok)
		}
	}
	for _, target := range []string{"REMOTE", "null", "isolated", ""} {
		if _, err := call(target, w.Root); err == nil {
			t.Errorf("accepted explicit runner %q", target)
		}
	}
	if _, err := call("remote", storage); err == nil || !strings.Contains(err.Error(), "cwd inside the workspace") {
		t.Fatalf("outside cwd: %v", err)
	}
}
