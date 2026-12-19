package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartupRuleSources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	repo := filepath.Join(home, "projects", "repo")
	profile := filepath.Join(home, "profile")
	for _, dir := range []string{repo, profile} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	w, err := Open(repo, filepath.Join(profile, "codex-auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, w, "AGENTS.md", "workspace body")
	put(t, w, "src/AGENTS.md", "nested body")
	for path, body := range map[string]string{
		filepath.Join(profile, "AGENTS.md"):       "profile body",
		filepath.Join(home, "projects/AGENTS.md"): "parent body",
		filepath.Join(home, "AGENTS.md"):          "home body",
	} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := w.LoadStartupInstructions(profile)
	if err != nil || strings.Contains(snapshot, "home body") || strings.Contains(snapshot, "nested body") {
		t.Fatalf("startup: %q, %v", snapshot, err)
	}
	last := -1
	for _, body := range []string{"profile body", "parent body", "workspace body"} {
		at := strings.Index(snapshot, body)
		if at <= last {
			t.Fatalf("unexpected order for %q in %s", body, snapshot)
		}
		last = at
	}
	// Fit the global block exactly. The closest project rule is considered next.
	start := strings.Index(snapshot, "<global-rules ")
	end := strings.Index(snapshot, "</global-rules>") + len("</global-rules>")
	w.ContextLimits = ContextLimits{instructionTotal: {bytes: len(instructionGuidance) + 2 + end - start, source: "command line"}}
	limited, err := w.LoadStartupInstructions(profile)
	if err != nil || !strings.Contains(limited, "profile body") || strings.Contains(limited, "parent body") || strings.Contains(limited, "workspace body") || !strings.Contains(limited, `omitted_count="2"`) {
		t.Fatalf("combined limit: %q, %v", limited, err)
	}
	w.ContextLimits = nil
	put(t, w, "AGENTS.md", "changed root")
	action := prep(t, w, "read_file", map[string]string{"path": "src/AGENTS.md"})
	if strings.Contains(action.Instructions, "changed root") || !strings.Contains(action.Instructions, "nested body") {
		t.Fatal(action.Instructions)
	}
	snapshot, err = w.LoadStartupInstructions(repo)
	if err != nil || strings.Count(snapshot, "changed root") != 1 || !strings.Contains(snapshot, `<global-rules from="AGENTS.md">`) {
		t.Fatalf("overlapping sources: %q, %v", snapshot, err)
	}
}

func TestNearestReadableScopedRules(t *testing.T) {
	w := testWorkspace(t)
	dir := w.Root
	for level := 0; level < 36; level++ {
		dir = filepath.Join(dir, fmt.Sprintf("level-%02d", level))
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf("RULE_%02d", level)
		switch level {
		case 33:
			body = "  \n"
		case 35:
			body = "\xff"
		}
		if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	w.AllowInstruction = func(path string, _ os.FileInfo) (bool, error) {
		return filepath.Base(filepath.Dir(path)) != "level-34", nil
	}
	rules, notes, err := w.AttachmentRules(nil, []string{filepath.Join(dir, "draft.png")})
	if err != nil || len(rules) != 32 || rules[0].Content != "RULE_01" || rules[31].Content != "RULE_32" {
		t.Fatalf("retained %d rules: %v", len(rules), err)
	}
	for _, reason := range []string{"selection cap", "a hook left it out", "unreadable rule file"} {
		if strings.Count(notes, reason) != 1 {
			t.Fatalf("missing or repeated omission %q: %s", reason, notes)
		}
	}
	var toolRules []ScopedRule
	toolContext, err := w.instructions(dir, &toolRules)
	if err != nil || len(toolRules) != len(rules) {
		t.Fatalf("tool selected %d rules: %v", len(toolRules), err)
	}
	for i, rule := range rules {
		if toolRules[i].Source != rule.Source {
			t.Fatalf("tool source %v differs from attached source %v", toolRules[i].Source, rule.Source)
		}
	}
	if !strings.Contains(toolContext, "selection cap") || !strings.Contains(toolContext, "unreadable rule file") {
		t.Fatal(toolContext)
	}
}

func TestAttachedRuleOmissionsAreBounded(t *testing.T) {
	w := testWorkspace(t)
	var paths []string
	for i := 0; i < 40; i++ {
		dir := filepath.Join(w.Root, fmt.Sprintf("folder%02d", i))
		if err := os.MkdirAll(filepath.Join(dir, "AGENTS.md"), 0700); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.Join(dir, "draft.png"))
	}
	var notices []string
	w.ContextNotice = func(text string) { notices = append(notices, text) }
	rules, notes, err := w.AttachmentRules(nil, paths)
	if err != nil || len(rules) != 0 || len(notices) != 33 || strings.Count(notes, "<project-rules-omitted from=") != 32 {
		t.Fatalf("%d rules, %d notices, %v: %s", len(rules), len(notices), err, notes)
	}
	if !strings.Contains(notes, `omitted_count="8" reasons="non-regular rule file:8"`) || !strings.Contains(notices[32], "8 additional records") || strings.Contains(notes, "folder32") {
		t.Fatalf("missing or unbounded omission summary: %s", notes)
	}
}
