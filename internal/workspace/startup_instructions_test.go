package workspace

import (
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
