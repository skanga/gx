package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestUserSkillDiscovery(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	profile := filepath.Join(base, "profile")
	root := filepath.Join(home, "projects", "repo")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	write := func(dir, name string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: review\ndescription: "+name+"\n---\nDetails for "+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, ".agents", "skills", "review"), "repo")
	write(filepath.Join(home, "projects", "skills", "review"), "ancestor")
	write(filepath.Join(profile, "skills", "review"), "managed")
	write(filepath.Join(home, ".codex", "skills", "review"), "codex")
	write(filepath.Join(home, "skills", "unlisted"), "unlisted")
	w, err := Open(root, filepath.Join(profile, "codex-auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var descriptions []string
	for _, skill := range w.SkillCatalog() {
		descriptions = append(descriptions, skill.Description)
		action := prep(t, w, "read_file", map[string]string{"path": skill.Path})
		body, err := action.Execute(context.Background())
		if err != nil || !strings.Contains(body, "Details for "+skill.Description) {
			t.Fatalf("load %q: %q, %v", skill.Path, body, err)
		}
	}
	if !slices.Equal(descriptions, []string{"repo", "ancestor", "managed", "codex"}) {
		t.Fatal(descriptions)
	}
}

func TestSkillAncestorsOutsideHome(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	repo := filepath.Join(base, "home2")
	root := filepath.Join(repo, "app")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: ../metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := workspaceSkillParents(root, home); !slices.Equal(got, []string{root, repo}) {
		t.Fatal(got)
	}
}

func TestSkillToolResourcesAndOffsets(t *testing.T) {
	w := testWorkspace(t)
	const main = ".gx/skills/gx-test-unique/SKILL.md"
	const resource = "reference.txt"
	root := filepath.Join(w.Root, filepath.Dir(main))
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	put(t, w, main, "---\nname: gx-test-unique\n---\nUse the reference.")
	content := "é\n" + strings.Repeat("a", 20<<10)
	put(t, w, filepath.Join(filepath.Dir(main), resource), content)
	run := func(args string) (string, error) {
		a, err := w.Prepare(context.Background(), model.Call{Name: "skill", Arguments: args})
		if err != nil {
			return "", err
		}
		return a.Execute(context.Background())
	}
	body, err := run(`{"location":".gx/skills/gx-test-unique/SKILL.md","resource":"reference.txt"}`)
	if err != nil || !strings.Contains(body, content) || !strings.Contains(body, `complete="true"`) {
		t.Fatal("whole resource", err)
	}
	body, err = run(`{"name":"gx-test-unique","resource":"reference.txt"}`)
	if err != nil || !strings.Contains(body, `next_offset="3"`) {
		t.Fatal("named first chunk", err)
	}
	body, err = run(`{"name":"gx-test-unique","resource":"reference.txt","offset":3}`)
	if err != nil || !strings.Contains(body, content[3:]) {
		t.Fatal("named continuation", err)
	}
	for _, args := range []string{
		`{"location":".gx/skills/gx-test-unique/SKILL.md","resource":"../outside"}`,
		`{"location":".gx/skills/gx-test-unique/SKILL.md","name":"wrong"}`,
		`{"location":"go.mod"}`,
		`{"location":".gx/skills/gx-test-unique/SKILL.md","offset":1}`,
		`{"name":"gx-test-unique","resource":"reference.txt","offset":1}`,
		`{"name":"gx-test-unique","offset":null}`,
	} {
		if _, err := run(args); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
}

func TestExplicitMentions(t *testing.T) {
	skills := []Skill{{Name: "review"}, {Name: "release-notes"}}
	for _, prompt := range []string{
		"Never use the $review. Use $release-notes.",
		"Example: \n~~~sh\n$review\n~~~\n$release-notes",
		"Literal `single `` $review `` span`; use $release-notes.",
		"Quoted “$review”; don't use $review; use $RELEASE-NOTES.",
		"Open @\"a $review\" or @./file\\ $review now. Use $release-notes.",
		"Please invoke the release_notes skill.",
		"Use $release-notes and $release-notes.",
	} {
		if got := skillMentions(prompt, skills); !slices.Equal(got, []string{"release-notes"}) {
			t.Errorf("%q: %v", prompt, got)
		}
	}
	if got := skillMentions("Use $release-notes then $review then $reviewer.", skills); !slices.Equal(got, []string{"release-notes", "review"}) {
		t.Fatal(got)
	}
}

func TestLinkedSkillIdentityAndSupportingFiles(t *testing.T) {
	w := testWorkspace(t)
	parent := filepath.Join(w.Root, ".gx")
	bank := filepath.Join(w.Root, "bank")
	actual := filepath.Join(w.Root, "source")
	for _, p := range []string{parent, bank, actual} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(from, to string) {
		t.Helper()
		if err := os.Symlink(from, to); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
	}
	link(bank, filepath.Join(parent, "skills"))
	logical := filepath.Join(bank, "alpha")
	link(actual, logical)
	link(actual, filepath.Join(bank, "beta"))
	body := "---\nname: gx-linked-test\n---\nPrimary text."
	put(t, w, "metadata.md", body)
	link(filepath.Join(w.Root, "metadata.md"), filepath.Join(actual, "SKILL.md"))
	put(t, w, "source/reference.txt", "Reference text.")
	link(filepath.Join(actual, "reference.txt"), filepath.Join(actual, "alias.txt"))
	var matches []Skill
	for _, s := range w.SkillCatalog() {
		if s.Name == "gx-linked-test" {
			matches = append(matches, s)
		}
	}
	if len(matches) != 1 || matches[0].Path != ".gx/skills/alpha/SKILL.md" {
		t.Fatalf("catalog entries: %v", matches)
	}
	prepare := func(resource string) (*Action, error) {
		return w.Prepare(context.Background(), model.Call{Name: "skill", Arguments: `{"name":"gx-linked-test","resource":"` + resource + `"}`})
	}
	for resource, expected := range map[string]string{"SKILL.md": body, "reference.txt": "Reference text."} {
		a, err := prepare(resource)
		if err != nil {
			t.Fatal(err)
		}
		result, err := a.Execute(context.Background())
		if err != nil || !strings.Contains(result, expected) {
			t.Fatal(result, err)
		}
	}
	if _, err := prepare("alias.txt"); err == nil {
		t.Fatal("linked supporting file accepted")
	}
	a, err := prepare("reference.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(logical); err != nil {
		t.Fatal(err)
	}
	link(t.TempDir(), logical)
	if _, err := a.Execute(context.Background()); err == nil {
		t.Fatal("read from rebound skill")
	}
}

func TestScopedSkillLocations(t *testing.T) {
	catalog := []Skill{
		{Name: "review", Path: ".gx/skills/review notes/SKILL.md"},
		{Name: "review", Path: ".agents/skills/hidden/SKILL.md"},
		{Name: "review", Description: "audit", Path: ".codex/skills/review&more/SKILL.md"},
	}
	assignSkillLocations(catalog)
	prefix, _, _ := strings.Cut(catalog[0].location, ":0/")
	if !strings.HasSuffix(catalog[0].location, ":0/review%20notes") || catalog[1].location != "" || catalog[2].location != prefix+":1/review%26more" {
		t.Fatal(catalog)
	}
	got, err := canonicalSkillLocation(prefix+":01/review&more", catalog)
	if err != nil || got != catalog[2].location {
		t.Fatal(got, err)
	}
	for _, leaf := range []string{"%2e%2e", "../review", "review%2fnotes", "%5c", "%ff", "%00", "%", ""} {
		if _, err := canonicalSkillLocation(prefix+":0/"+leaf, catalog); err == nil {
			t.Fatalf("accepted %q", leaf)
		}
	}
	previous := catalog[2].location
	catalog[2].Path = ".agents/skills/review&more/SKILL.md"
	assignSkillLocations(catalog)
	if _, err := canonicalSkillLocation(previous, catalog); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatal(err)
	}
}

func TestBoundSkillsWithOrdinaryPrompt(t *testing.T) {
	w := testWorkspace(t)
	const path = ".gx/skills/selected/SKILL.md"
	put(t, w, path, "---\nname: selected\n---\nRead the checklist.")
	skills := w.SkillCatalog()
	var selected Skill
	for _, s := range skills {
		if s.Path == path {
			selected = s
		}
	}
	if selected.Path == "" {
		t.Fatal("missing selected skill")
	}
	var summary string
	section, _, err := w.ExplicitSkillContext(context.Background(), "Fix the test.", skills, []Skill{selected, selected}, func(s string) { summary = s })
	if err != nil || strings.Count(section, "Read the checklist.") != 1 || !strings.Contains(summary, "1 requested skill loaded") {
		t.Fatalf("selected skills %q, summary %q, error %v", section, summary, err)
	}
}

func TestSkillResourceLimitNotices(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	w := testWorkspace(t)
	const path = ".gx/skills/notices/SKILL.md"
	const resource = "help&notes.txt"
	put(t, w, path, "---\nname: notices\n---\nSee help.")
	put(t, w, filepath.Join(filepath.Dir(path), resource), "one\ntwo\nthree\n")
	if err := w.ContextLimits.Set("skill_chunk_bytes=5"); err != nil {
		t.Fatal(err)
	}
	if err := w.ContextLimits.Set("skill_file_bytes=10"); err != nil {
		t.Fatal(err)
	}
	var notices []string
	w.ContextNotice = func(s string) { notices = append(notices, s) }
	run := func(args string) (string, error) {
		action, err := w.Prepare(context.Background(), model.Call{Name: "skill", Arguments: args})
		if err != nil {
			return "", err
		}
		return action.Execute(context.Background())
	}
	output, err := run(`{"name":"notices","resource":"help&notes.txt"}`)
	if err != nil || !strings.Contains(output, `next_offset="4"`) || len(notices) != 1 || !strings.Contains(notices[0], `"notices/help&amp;notes.txt" truncated:`) {
		t.Fatalf("%q %q %v", output, notices, err)
	}
	output, err = run(`{"name":"notices","resource":"help&notes.txt","offset":4}`)
	if err != nil || !strings.Contains(output, `resource="help&amp;notes.txt" override=`) || len(notices) != 2 || !strings.Contains(notices[1], "remainder blocked:") {
		t.Fatalf("%q %q %v", output, notices, err)
	}
	_, err = run(`{"location":".gx/skills/notices/SKILL.md","resource":"help&notes.txt"}`)
	if err == nil || len(notices) != 3 || err.Error() != notices[2] {
		t.Fatalf("blocked whole resource: %q %v", notices, err)
	}
}

func TestExplicitMixedSkillReport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	w := testWorkspace(t)
	put(t, w, "skills/check/SKILL.md", "---\nname: check\n---\nCHECK_BODY")
	for _, folder := range []string{"first", "second"} {
		put(t, w, "skills/"+folder+"/SKILL.md", "---\nname: review\n---\nREVIEW_BODY")
	}
	var printed strings.Builder
	catalog := w.SkillCatalog()
	body, report, err := w.ExplicitSkillContext(context.Background(), "Use $check and $review.", catalog, nil, func(s string) { printed.WriteString(s) })
	const summary = "Requested skills · 1 loaded · 1 failed (ctrl+o for details)\n├ Loaded skill check\n└ Could not load review: ambiguous name"
	if err != nil || report == nil || report.Summary != summary || printed.String() != summary+"\n" {
		t.Fatalf("%+v %q %v", report, printed.String(), err)
	}
	if !strings.Contains(body, "CHECK_BODY") || strings.Contains(body, "REVIEW_BODY") || strings.Contains(body, "ctrl+o") {
		t.Fatal(body)
	}
	for _, s := range catalog {
		if s.Name == "review" && !strings.Contains(report.Details, s.modelLocation()) {
			t.Fatal(report.Details)
		}
	}
}

func TestFXSkillMentionBoundaries(t *testing.T) {
	skills := []Skill{{Name: "review-notes"}, {Name: "review"}, {Name: "Å"}, {Name: "å"}}
	cases := []struct {
		prompt string
		want   []string
	}{
		{"Use review@notes skill", []string{"review-notes"}},
		{"Use @review-notes skill", nil},
		{"not uſe $review", []string{"review"}},
		{"Do not use the $review", nil},
		{"$å and $Å", []string{"å", "Å"}},
		{"“example \\” $review", []string{"review"}},
		{"@\"unfinished\n$review", []string{"review"}},
		{"@\"unfinished\\\n$review", []string{"review"}},
		{"@'file'\"with $review here\" $Å", []string{"Å"}},
		{"~~~\ncode\n~~~\u00a0\n$review", nil},
	}
	for _, tc := range cases {
		if got := skillMentions(tc.prompt, skills); !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q want %q", tc.prompt, got, tc.want)
		}
	}
	for _, tc := range []struct {
		text   string
		inside bool
	}{
		{"@file\\ $review", true}, {"@\"part\t$review", false}, {"@\"ok\"'suffix $review'", true},
	} {
		if got := InsideFileMention(tc.text, strings.IndexByte(tc.text, '$')); got != tc.inside {
			t.Errorf("file mention in %q: got %v", tc.text, got)
		}
	}
}
