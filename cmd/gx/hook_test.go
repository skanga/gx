package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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
