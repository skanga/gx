package profile

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestHookConfigUsesExactKeysAndKeepsValidNeighbors(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "hooks.json")
	doc := `{
  "Hooks":{"Stop":[{"hooks":[{"type":"command","command":"wrong top key"}]}]},
  "hooks":{"PreToolUse":[
   {"matcher":null,"hooks":[]},
   {"Hooks":[{"type":"command","command":"wrong group key"}]},
   {"matcher":"Read","hooks":[
    {"Type":"command","command":"wrong type key"},
    {"type":"command","Command":"wrong command key"},
    {"type":"command","command":"true","COMMAND":"false","args":[null]},
    {"type":"command","command":"true","id":"ok","ID":"wrong","args":[""],"timeout":1000,"async":true}
   ],"note":true}
  ]},
  "CLAUDE_SETTINGS":true
 }`
	if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := LoadHooks(root, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Hooks) != 1 {
		t.Fatal(list.Hooks)
	}
	h := list.Hooks[0]
	if h.ID != "ok" || h.TimeoutMS != 600000 || !slices.Equal(h.Argv, []string{"true", ""}) || !h.Matches("Read") || list.claudeSettings {
		t.Fatal(h)
	}
	var got []string
	for _, p := range list.Problems {
		got = append(got, p.Where+" "+p.Message)
	}
	want := []string{
		"hooks.PreToolUse[0] matcher must be a string",
		`hooks.PreToolUse[1] a hook group needs a "hooks" list`,
		`hooks.PreToolUse[2].note unknown key "note"`,
		`hooks.PreToolUse[2].hooks[0] type must be "command"`,
		"hooks.PreToolUse[2].hooks[1] command must be a non-empty string or a list of strings",
		"hooks.PreToolUse[2].hooks[2] args must be a list of strings",
		"hooks.PreToolUse[2].hooks[3] timeout is above 600 seconds; gx uses 600",
		"hooks.PreToolUse[2].hooks[3] async hooks are not supported yet; this hook runs and gx waits for it",
		`hooks.PreToolUse[2].hooks[3].ID unknown key "ID"`,
		`Hooks unknown key "Hooks"`,
		`CLAUDE_SETTINGS unknown key "CLAUDE_SETTINGS"`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("diagnostics: %q", got)
	}
}

func TestHookConfigRejectsDuplicateKeysBeforeLoadingCommands(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	doc := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]},"extra":{"other":1,"other":2}}`
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := LoadHooks(root, repo)
	if err != nil || len(list.Hooks) != 0 || len(list.Problems) != 1 || list.Problems[0].Message != "not valid JSON: DuplicateField" {
		t.Fatal(list, err)
	}
}

func TestHookArgvReviewQuotesShellPunctuation(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	doc := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":["printf","%s","a:b","c'd","x=y","@u","1+2"]}]}]}}`
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := LoadHooks(root, repo)
	if err != nil {
		t.Fatal(err)
	}
	review := list.FolderReview()
	if len(review.Hooks) != 1 {
		t.Fatal(review.Hooks)
	}
	h := review.Hooks[0]
	if h.Command != `printf '%s' 'a:b' 'c'\''d' 'x=y' '@u' '1+2'` || h.ID != "832ec4586846" {
		t.Fatal(h)
	}
}
