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
