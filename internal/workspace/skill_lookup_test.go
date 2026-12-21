package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/model"
)

func TestSkillLookupRevalidatesAdvertisedCopy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	w := testWorkspace(t)
	const path = "skills/selected/SKILL.md"
	put(t, w, path, "---\nname: workflow\n---\nOLD")
	put(t, w, "skills/twin/SKILL.md", "---\nname: workflow\n---\nOTHER")
	skills, _, release := w.DiscoverSkillsPinned()
	defer release()
	selected := skills[0]
	if selected.Path != path {
		t.Fatal(selected.Path)
	}
	raw, _ := json.Marshal(map[string]string{"location": selected.modelLocation()})
	call := model.Call{Name: "skill", Arguments: string(raw)}
	prepare := func() (*Action, error) { return w.prepareSkill(call, skills) }
	// Editors may save by renaming another inode over the selected file.
	put(t, w, "replacement", "---\nname: workflow\n---\nUPDATED")
	if err := os.Rename(filepath.Join(w.Root, "replacement"), filepath.Join(w.Root, path)); err != nil {
		t.Fatal(err)
	}
	action, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	text, err := action.Execute(context.Background())
	if err != nil || !strings.Contains(text, "UPDATED") || strings.Contains(text, "OTHER") {
		t.Fatalf("%q %v", text, err)
	}
	put(t, w, path, "---\nname: different\n---\nRENAMED BODY")
	if _, err = action.Execute(context.Background()); err == nil {
		t.Fatal("accepted a different identity after approval")
	}
	if _, err = prepare(); err == nil || !strings.Contains(err.Error(), "does not match the skill advertised at location") {
		t.Fatal(err)
	}
	var notice string
	w.SkillDiagnostic = func(msg string) { notice = msg }
	put(t, w, path, "---\ndescription: no name\n---\nMALFORMED BODY")
	if _, err = prepare(); err == nil || !strings.HasPrefix(err.Error(), discoveryMarker) || !strings.Contains(err.Error(), "was not found at advertised location") || !strings.Contains(notice, "missing_name") {
		t.Fatalf("%v %q", err, notice)
	}
	if err = os.Remove(filepath.Join(w.Root, path)); err != nil {
		t.Fatal(err)
	}
	current := w.SkillCatalog()
	text, _, err = w.ExplicitSkillContext(context.Background(), "use it", current, []Skill{selected}, nil)
	if err != nil || !strings.Contains(text, "Refresh available skills and retry") || strings.Contains(text, "OTHER") {
		t.Fatalf("%q %v", text, err)
	}
}

func TestSkillLookupEscapedBound(t *testing.T) {
	for limit := uint64(0); limit <= 512; limit++ {
		for _, location := range []string{"", strings.Repeat("𝄞<&", 256)} {
			msg := skillLookupError(strings.Repeat("名<&", 256), location, false, limit).Error()
			if uint64(len(msg)) > limit || !utf8.ValidString(msg) || strings.Contains(msg, "<") {
				t.Fatalf("limit %d: %q", limit, msg)
			}
			if limit >= 180 && (!strings.Contains(msg, "Refresh available skills") || !strings.HasSuffix(msg, ".")) {
				t.Fatalf("lost recovery instruction at %d: %q", limit, msg)
			}
		}
	}
}

func TestToolboxRediscoverDuplicateAfterFirstOpen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	w := testWorkspace(t)
	put(t, w, "skills/a/SKILL.md", "---\nname: workflow\n---\nFIRST")
	catalog := w.SkillCatalog()
	call := model.Call{Name: "toolbox", Arguments: `{"open":"workflow"}`}
	first, err := w.prepareToolbox(call, catalog)
	if err != nil {
		t.Fatal(err)
	}
	body, err := first.Execute(context.Background())
	if err != nil || !strings.Contains(body, "FIRST") {
		t.Fatal(body, err)
	}
	put(t, w, "skills/b/SKILL.md", "---\nname: workflow\n---\nSECOND")
	_, err = w.prepareToolbox(call, catalog)
	if err == nil || !strings.Contains(err.Error(), `Skill "workflow" is ambiguous.`) {
		t.Fatal(err)
	}
	for _, s := range w.SkillCatalog() {
		if !strings.Contains(err.Error(), s.modelLocation()) {
			t.Fatal("missing candidate", err)
		}
		retry, _ := json.Marshal(map[string]string{"open": s.modelLocation()})
		action, e := w.prepareToolbox(model.Call{Name: "toolbox", Arguments: string(retry)}, catalog)
		if e != nil {
			t.Fatal("retry", e)
		}
		body, e := action.Execute(context.Background())
		if e != nil || !strings.Contains(body, "FIRST") && !strings.Contains(body, "SECOND") {
			t.Fatal(body, e)
		}
	}
	exact, _ := json.Marshal(map[string]string{"open": catalog[0].modelLocation()})
	action, err := w.prepareToolbox(model.Call{Name: "toolbox", Arguments: string(exact)}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	body, err = action.Execute(context.Background())
	if err != nil || !strings.Contains(body, "FIRST") || strings.Contains(body, "SECOND") {
		t.Fatal(body, err)
	}
}
