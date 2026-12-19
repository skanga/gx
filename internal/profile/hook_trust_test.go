package profile

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrustFileInvalidatesAllApprovals(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	t.Setenv("AI_AGENT", "")
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(`{"hooks":{"Stop":[{"hooks":[{"id":"ok","type":"command","command":"true"}]}]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ChangeHookTrust(context.Background(), root, repo, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, HooksTrustFile)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(original, &doc); err != nil {
		t.Fatal(err)
	}
	// The valid grant comes first. An unrelated malformed entry invalidates the whole store.
	approved := string(doc["approved"])
	doc["approved"] = json.RawMessage(approved[:len(approved)-1] + `,{"path":"/bad","hooks_sha256":"zzz"}]`)
	invalid, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, invalid, 0600); err != nil {
		t.Fatal(err)
	}
	list, err := LoadHooks(root, repo)
	if err != nil || !list.Refused || len(list.Hooks) != 1 || list.Hooks[0].Status != "waiting" || len(list.Problems) != 1 {
		t.Fatal(list, err)
	}
	problem := list.Problems[0]
	if problem.File != path || problem.Where != "" || problem.Message != errInvalidHookTrust.Error() {
		t.Fatal(problem)
	}
	_, err = ChangeHookTrust(context.Background(), root, repo, true)
	var refusal *HookCommandError
	if !errors.As(err, &refusal) || refusal.Code != "TrustFileRefused" {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(invalid) {
		t.Fatal("refused store was overwritten", err)
	}
	if err = os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	list, err = LoadHooks(root, repo)
	if err != nil || list.Refused || list.Hooks[0].Status != "trusted" {
		t.Fatal(list, err)
	}
}

func TestHookTrustWireFormat(t *testing.T) {
	hash := strings.Repeat("AB", 32)
	for _, doc := range []string{
		`[]`, `{}`, `{"Version":1}`, `{"version":1.0}`, `{"version":1,"version":1}`,
		`{"version":1,"ignored":{"key":0,"key":1}}`, `{"version":1,"disabled":null}`,
		`{"version":1,"folders":[""]}`, `{"version":1,"disabled":[{"workspace":"repo"}]}`,
		`{"version":1,"approved":[{"path":"x","hooks_sha256":"` + hash + `","workspace":null}]}`,
		`{"version":1,"trusted":[{"digest":"` + hash + `","label":"ok","by":"unknown"}]}`,
		`{"version":1,"trusted":[{"digest":"` + hash + `","label":null}]}`,
		`{"version":1,"folders":[` + strings.Repeat(`"a",`, maxHookTrustEntries) + `"a"]}`,
	} {
		if _, err := parseHookTrust([]byte(doc)); !errors.Is(err, errInvalidHookTrust) {
			t.Fatalf("accepted malformed trust file: %.100s", doc)
		}
	}
	entry := `{"path":"/hook","hooks_sha256":"` + hash + `"}`
	doc := `{"version":1,"folders":["a","a"],"approved":[` + entry + `,` + entry + `,{"workspace":"","path":"/hook","hooks_sha256":"` + hash + `"}],"trusted":[{"digest":"` + hash + `","label":"","by":"agent"}]}`
	store, err := parseHookTrust([]byte(doc))
	if err != nil || len(store.Folders) != 1 || len(store.Approved) != 2 || len(store.Trusted) != 1 || store.Approved[0].Digest != strings.ToLower(hash) || store.Approved[0].sameSource(store.Approved[1]) {
		t.Fatal(store, err)
	}
	data, err := json.Marshal(store)
	if err != nil {
		t.Fatal(err)
	}
	again, err := parseHookTrust(data)
	if err != nil || !again.Approved[1].matches(store.Approved[1]) {
		t.Fatal(again, err)
	}
}
