package profile

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHookTrustMatchesReference(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	dir := filepath.Join(repo, ".gx")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "hooks.json")
	doc := `{"hooks":{"PreCompact":[{"matcher":"manual","hooks":[{"type":"command","command":"echo one"},{"type":"command","id":"foo","command":"echo two","timeout":12}]}],"PostCompact":[{"hooks":[{"type":"command","command":"echo three"}]}]}}`
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(doc)
	check := func(status string) {
		t.Helper()
		l, e := LoadHooks(root, repo)
		if e != nil || len(l.Hooks) != 3 {
			t.Fatal(l, e)
		}
		for _, h := range l.Hooks {
			if h.Status != status {
				t.Fatal(h)
			}
		}
	}
	check("waiting")
	t.Setenv("AI_AGENT", "gx")
	if _, err := ChangeHookTrust(context.Background(), root, repo, true); err == nil {
		t.Fatal("accepted agent trust")
	}
	t.Setenv("AI_AGENT", "")
	if _, err := ChangeHookTrust(context.Background(), root, repo, true); err != nil {
		t.Fatal(err)
	}
	check("trusted")
	data, err := os.ReadFile(filepath.Join(root, HooksTrustFile))
	if err != nil {
		t.Fatal(err)
	}
	var store hookTrust
	if err = json.Unmarshal(data, &store); err != nil || len(store.Approved) != 1 || store.Approved[0].Digest != "397c72a9cdb0c1b4225a4793e84891b287e7a1b42cf90e61db43f352cb240725" {
		t.Fatal(store, err)
	}
	write(`{"$schema":"different",` + doc[1:])
	check("trusted")
	write(strings.ReplaceAll(doc, "echo two", "echo four"))
	check("changed")
	if _, err := ChangeHookTrust(context.Background(), root, repo, false); err != nil {
		t.Fatal(err)
	}
	check("waiting")
}

func TestDisabledHookState(t *testing.T) {
	root, first, second := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("AI_AGENT", "")
	doc := `{"hooks":{"PreCompact":[{"hooks":[{"id":"guard","type":"command","command":"true"}]}]}}`
	path := filepath.Join(root, "hooks.json")
	write := func(def string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(def), 0600); err != nil {
			t.Fatal(err)
		}
	}
	state := func(repo, want string) {
		t.Helper()
		list, err := LoadHooks(root, repo)
		if err != nil || len(list.Hooks) != 1 || list.Hooks[0].Status != want {
			t.Fatal(list, err)
		}
	}
	toggle := func(repo string, off bool) {
		t.Helper()
		if err := SetHookDisabled(context.Background(), root, repo, "guard", off); err != nil {
			t.Fatal(err)
		}
	}
	trust := func() {
		t.Helper()
		if _, err := ChangeHookTrust(context.Background(), root, first, true); err != nil {
			t.Fatal(err)
		}
	}
	write(doc)
	toggle(first, true)
	state(first, "disabled")
	state(second, "waiting")
	trust()
	state(first, "disabled")
	state(second, "trusted")
	t.Setenv("AI_AGENT", "gx")
	if err := SetHookDisabled(context.Background(), root, second, "guard", true); err == nil {
		t.Fatal("agent disabled a hook")
	}
	toggle(first, false)
	state(first, "trusted")
	t.Setenv("AI_AGENT", "")
	toggle(first, true)
	write(strings.Replace(doc, "true", "false", 1))
	toggle(first, false)
	state(first, "changed")
	toggle(first, true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	toggle(first, false)
	if err := SetHookDisabled(context.Background(), root, first, "guard", false); err == nil {
		t.Fatal("enabled an unknown hook twice")
	}
	write(doc)
	state(first, "trusted")
}

func TestFolderReviewApprovesOnlyShownHookFiles(t *testing.T) {
	root, workspace := t.TempDir(), t.TempDir()
	t.Setenv("AI_AGENT", "")
	if err := os.Mkdir(filepath.Join(workspace, ".gx"), 0700); err != nil {
		t.Fatal(err)
	}
	doc := []byte(`{"hooks":{"Stop":[{"hooks":[{"id":"original","type":"command","command":"true"}]}]}}`)
	local := filepath.Join(workspace, ".gx", "hooks.json")
	if err := os.WriteFile(local, doc, 0600); err != nil {
		t.Fatal(err)
	}
	list, err := LoadHooks(root, workspace)
	if err != nil {
		t.Fatal(err)
	}
	review := list.FolderReview()
	if len(review.Hooks) != 1 || review.Hooks[0].File != local {
		t.Fatal(review.Hooks)
	}
	// A profile file appeared while the person was reading the listing.
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), doc, 0600); err != nil {
		t.Fatal(err)
	}
	if err := review.Confirm(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	list, err = LoadHooks(root, workspace)
	if err != nil || len(list.Hooks) != 2 {
		t.Fatal(list, err)
	}
	for _, h := range list.Hooks {
		if (h.Status == "trusted") != (h.File == local) {
			t.Fatalf("unexpected decision for %s: %s", h.File, h.Status)
		}
	}
}

func TestClaudeHookDiscoveryAndTrust(t *testing.T) {
	home, root, repo := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AI_AGENT", "")
	write := func(path, doc string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	}
	settings := `{"hooks":{"Stop":[{"hooks":[{"id":"done","type":"command","command":"echo done"}]}]}}`
	local := filepath.Join(repo, ".claude", "settings.local.json")
	for _, path := range []string{filepath.Join(home, ".claude", "settings.json"), filepath.Join(repo, ".claude", "settings.json"), local} {
		write(path, settings)
	}
	optIn := `{"claude_settings":true}`
	write(filepath.Join(repo, ".gx", "hooks.json"), optIn)
	load := func() HookInventory {
		t.Helper()
		list, err := LoadHooks(root, repo)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	if list := load(); len(list.Hooks) != 0 || len(list.Problems) != 1 {
		t.Fatal(list)
	}
	write(filepath.Join(root, "hooks.json"), optIn)
	list := load()
	if len(list.Hooks) != 3 {
		t.Fatal(list)
	}
	for i, layer := range []string{"claude_user", "claude_project", "claude_project"} {
		if h := list.Hooks[i]; h.Layer != layer || h.Status != "waiting" {
			t.Fatal(h)
		}
	}
	review := list.FolderReview()
	write(local, strings.ReplaceAll(settings, "echo done", "echo changed"))
	if err := review.Confirm(context.Background(), root); err == nil {
		t.Fatal("approved changed Claude hook")
	}
	if err := load().FolderReview().Confirm(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	for _, h := range load().Hooks {
		if h.Status != "trusted" {
			t.Fatal(h)
		}
	}
	write(local, `{"model":"different",`+strings.ReplaceAll(settings[1:], "echo done", "echo changed"))
	if h := load().Hooks[2]; h.Status != "trusted" {
		t.Fatal(h)
	}
	if _, err := ChangeHookTrust(context.Background(), root, repo, false); err != nil {
		t.Fatal(err)
	}
	for i, h := range load().Hooks {
		if i == 0 && h.Status != "trusted" || i > 0 && h.Status != "waiting" {
			t.Fatal(h)
		}
	}
	list, err := LoadHooks(root, home)
	if err != nil || len(list.Hooks) != 1 || list.Hooks[0].Layer != "claude_user" {
		t.Fatal(list, err)
	}
}
