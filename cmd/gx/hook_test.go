package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
		err := hookCommand(storage, append(args, "--json"), &out)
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
