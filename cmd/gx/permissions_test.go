package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the saved profile across real CLI launches, including a tool call
// that would run automatically in auto but needs approval in the saved mode.
func TestPermissionModeAcrossLaunches(t *testing.T) {
	repo, home := t.TempDir(), filepath.Join(t.TempDir(), "profile")
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(input, mode string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODEL=fixture", "GX_HOME="+home, "GX_MODE="+mode)
		cmd.Stdin = strings.NewReader(input)
		raw, err := cmd.CombinedOutput()
		return string(raw), err
	}
	result := func(input, mode string, args ...string) string {
		t.Helper()
		out, err := run(input, mode, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return out
	}
	check := func(mode, want string) {
		t.Helper()
		out := result("", mode, "permissions", "--json")
		var v struct {
			Mode, Kind    string
			Rules, Grants []string
		}
		if json.Unmarshal([]byte(out), &v) != nil || v.Kind != "permissions" || v.Mode != want || v.Grants == nil || v.Rules == nil {
			t.Fatal(out)
		}
	}
	check("", "auto")
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("inspection created profile", err)
	}
	result("/permissions full-access\n/quit\n", "")
	check("", "full-access")
	check("ask", "ask")
	result("/mode auto\n/quit\n", "")
	check("", "full-access")
	result("/permissions reset\n/quit\n", "")
	check("", "ask")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("", "", "ask", "--no-save", "--json", "inspect file"); err == nil || !strings.Contains(out, "NonInteractivePermissionRequired") {
		t.Fatal(err, out)
	}
	if out := result("", "", "ask", "--auto", "--json", "--no-save", "inspect file"); !strings.Contains(out, "Verified.") {
		t.Fatal(out)
	}
	check("", "ask")
	result("/allowlist global add command pwd -*\n/allowlist workspace add tool read_file\n/quit\n", "")
	if out := result("", "", "permissions", "--json"); !strings.Contains(out, `"permission":"read"`) || strings.Contains(out, `"permission":"bash"`) {
		t.Fatal(out)
	}
	if out := result("", "", "ask", "--json", "--no-save", "inspect file"); !strings.Contains(out, "Verified.") {
		t.Fatal(out)
	}
	result("/allowlist remove tool read_file\n/quit\n", "")
	if out := result("", "", "permissions", "--json"); !strings.Contains(out, `"pattern":"pwd -*"`) {
		t.Fatal(out)
	}
	if out, err := run("", "", "ask", "--no-save", "--json", "inspect file"); err == nil || !strings.Contains(out, "NonInteractivePermissionRequired") {
		t.Fatal(err, out)
	}
	result("/allowlist global reset commands\n/quit\n", "")
	check("", "ask")

}
