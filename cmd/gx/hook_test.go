package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestHookCommandStateAndShow(t *testing.T) {
	storage := t.TempDir()
	t.Setenv("AI_AGENT", "")
	doc := `{"hooks":{"PreCompact":[{"matcher":"manual","hooks":[{"id":"guard","type":"command","command":["echo","a b"],"timeout":0.125,"on_failure":"block"}]}]}}`
	if err := os.WriteFile(filepath.Join(storage, "hooks.json"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(fail bool, args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		err := hookCommand(context.Background(), storage, append(args, "--json"), &out)
		if errors.Is(err, errReported) != fail || !fail && err != nil {
			t.Fatal(args, err, out.String())
		}
		var reply map[string]any
		if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
			t.Fatal(err, out.String())
		}
		return reply
	}
	if r := call(false, "disable", "guard"); r["kind"] != "hook_state" || r["disabled"] != true {
		t.Fatal(r)
	}
	hook := call(false, "show", "guard")["hook"].(map[string]any)
	if hook["status"] != "disabled" || hook["matcher"] != "manual" || hook["timeout_seconds"] != 0.125 || hook["command"] != "echo 'a b'" || hook["on_failure"] != "block" || len(hook["named_files"].([]any)) != 0 {
		t.Fatal(hook)
	}
	if r := call(false, "enable", "guard"); r["disabled"] != false {
		t.Fatal(r)
	}
	if r := call(false, "show", "guard")["hook"].(map[string]any); r["status"] != "waiting" {
		t.Fatal(r)
	}
	for _, verb := range []string{"enable", "disable", "show"} {
		if r := call(true, verb, "missing"); r["code"] != "UnknownHook" {
			t.Fatal(r)
		}
		if r := call(true, verb); r["code"] != "HookNeedsId" {
			t.Fatal(r)
		}
	}
	t.Setenv("AI_AGENT", "gx")
	for _, args := range [][]string{{"disable", "guard"}, {"trust"}, {"untrust"}} {
		if r := call(true, args...); r["code"] != "TrustNeedsPerson" {
			t.Fatal(r)
		}
	}
}

func TestHookTestExecutesMatchingCommandsAccordingToTrust(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
	storage := t.TempDir()
	t.Setenv("AI_AGENT", "")
	doc := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"id":"guard","type":"command","command":"echo denied >&2; exit 2"}]}]}}`
	if err := os.WriteFile(filepath.Join(storage, "hooks.json"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		if err := hookCommand(context.Background(), storage, append(args, "--json"), &out); err != nil {
			t.Fatal(err, out.String())
		}
		var reply map[string]any
		if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	test := func(match string) map[string]any { return call("test", "PreToolUse", "--match", match) }
	if r := test("read_file"); r["ran"] != float64(0) {
		t.Fatal(r)
	}
	if r := test("shell"); r["ran"] != float64(1) || r["decision"] != "deny" || r["reason"] != "denied" {
		t.Fatal(r)
	}
	if result := call("log"); len(result["entries"].([]any)) != 1 {
		t.Fatal(result)
	}
	entry := call("log", "--limit=1")["entries"].([]any)[0].(map[string]any)
	if entry["decision"] != "deny" || entry["event"] != "PreToolUse" || entry["match"] != "shell" || entry["reason"] != "denied" || entry["surface"] != "ask" || entry["session_id"] != nil {
		t.Fatal(entry)
	}
	t.Setenv("AI_AGENT", "gx")
	if r := test("shell"); r["ran"] != float64(0) || r["skipped_waiting"] != float64(1) {
		t.Fatal(r)
	}
	t.Setenv("AI_AGENT", "")
	call("trust")
	t.Setenv("AI_AGENT", "gx")
	if r := test("shell"); r["decided_by"] != "guard" {
		t.Fatal(r)
	}
	t.Setenv("AI_AGENT", "")
	call("disable", "guard")
	if r := test("shell"); r["ran"] != float64(0) {
		t.Fatal(r)
	}
}

func TestHookTrustCoversProjectMCP(t *testing.T) {
	storage, repo := t.TempDir(), t.TempDir()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("AI_AGENT", "")
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(storage, "settings.json")
	workspace := map[string]any{"disabledMcpjsonServers": []string{"denied"}, "enabledMcpjsonServers": []string{"allowed"}}
	raw, err := json.Marshal(map[string]any{"workspaces": map[string]any{repo: workspace}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	call := func(verb string, mcp bool) {
		t.Helper()
		var out bytes.Buffer
		if err := hookCommand(context.Background(), storage, []string{verb, "--json"}, &out); err != nil {
			t.Fatal(err)
		}
		var r map[string]any
		if err := json.Unmarshal(out.Bytes(), &r); err != nil || r["mcp"] != mcp || verb == "untrust" && r["removed"] != mcp {
			t.Fatal(r, err)
		}
	}
	call("trust", false)
	manifest := filepath.Join(repo, ".mcp.json")
	if err := os.WriteFile(manifest, []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	call("trust", true)
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	call("untrust", true)
	call("untrust", false)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, saved); err != nil || !bytes.Equal(raw, compact.Bytes()) {
		t.Fatal(string(raw), string(saved), err)
	}
}

func TestHookFlagPlacementAndDiagnostics(t *testing.T) {
	// Sample events can execute workspace hooks even before trust is granted.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(cwd); err != nil {
			t.Error(err)
		}
	})
	storage := t.TempDir()
	for _, tc := range []struct {
		args, want string
		fail       bool
	}{
		{"--match foo test PreToolUse", "No hook matched PreToolUse for \"foo\".", false},
		{"test PreToolUse --match --json", "No hook matched PreToolUse for \"--json\".", false},
		{"--input={} test --match=first --match final PreToolUse", "No hook matched PreToolUse for \"final\".", false},
		{"lst", "gx hook: unknown command lst (did you mean list?)\nusage: gx hook <command> ...", true},
		{"list --match foo", "usage: gx hook <command> ...", true},
		{"list --jsno --json", "unknown flag --jsno (did you mean --json?)", true},
		{"log --limit --json", "InvalidHookLimit", true},
		{"-- list --json", "TooManyHookArgs", true},
	} {
		t.Run(tc.args, func(t *testing.T) {
			var out bytes.Buffer
			err := hookCommand(context.Background(), storage, strings.Fields(tc.args), &out)
			var usage *usageError
			if (err != nil) != tc.fail || tc.fail && !errors.As(err, &usage) {
				t.Fatalf("unexpected error %v", err)
			}
			got := out.String()
			if err != nil && !errors.Is(err, errReported) {
				got = err.Error()
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
