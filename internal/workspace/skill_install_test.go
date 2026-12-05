package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillInstallationReplacement(t *testing.T) {
	w := testWorkspace(t)
	const meta = "---\nname: installed\ndescription: fixture\n---\n"
	put(t, w, "pack/nested/SKILL.md", meta+"old")
	put(t, w, "pack/nested/.git/config", "private git state")
	put(t, w, "pack/nested/assets/icon.bin", "\xff\x00\xf0")
	put(t, w, "pack/broken/SKILL.md", "---\nname: broken\ndescription: bad\n  nested: field\n---\n")
	source := filepath.Join(w.Root, "pack")
	install := func() (string, error) { return w.InstallLocalSkills(context.Background(), source, "") }
	out, err := install()
	if err != nil || out != "Installed 1 skill(s) into gx.\n- installed\n" {
		t.Fatal(out, err)
	}
	profile := filepath.Dir(w.authPath)
	dest := filepath.Join(profile, "skills", "nested")
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dest, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if read("assets/icon.bin") != "\xff\x00\xf0" {
		t.Fatal("binary asset changed")
	}
	if _, err := os.Lstat(filepath.Join(dest, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("installed git metadata", err)
	}
	put(t, w, "pack/nested/SKILL.md", meta+"new")
	// Recreate the state of an interruption after the previous skill was
	// moved aside. A failed subsequent copy must leave the prior skill visible.
	transaction := filepath.Join(profile, ".skill-transactions", "nested")
	if err := os.MkdirAll(transaction, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dest, filepath.Join(transaction, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.authPath, []byte("private fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	secretAlias := filepath.Join(source, "nested", "assets", "copy")
	if err := os.Link(w.authPath, secretAlias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, err := install(); !errors.Is(err, errPrivateFile) {
		t.Fatalf("copy returned %v", err)
	}
	if read("SKILL.md") != meta+"old" {
		t.Fatal("lost previous installation")
	}
	if err := os.Remove(secretAlias); err != nil {
		t.Fatal(err)
	}
	out, err = install()
	if err != nil || !strings.Contains(out, "- installed") || read("SKILL.md") != meta+"new" {
		t.Fatal(out, err)
	}
}

func TestSkillInstallationSkipsLinks(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "pack/ok/SKILL.md", "# ok")
	put(t, w, "hidden/SKILL.md", "# outside")
	if err := os.Symlink(filepath.Join(w.Root, "hidden"), filepath.Join(w.Root, "pack", "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(w.Root, "hidden", "SKILL.md"), filepath.Join(w.Root, "pack", "ok", "ref")); err != nil {
		t.Fatal(err)
	}
	got, err := w.InstallLocalSkills(context.Background(), "pack", "")
	if err != nil || got != "Installed 1 skill(s) into gx.\n- ok\n" {
		t.Fatal(got, err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(w.authPath), "skills", "ok", "ref")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("copied link", err)
	}
}

func TestGitSkillSources(t *testing.T) {
	w := testWorkspace(t)
	for _, tc := range []struct{ input, filter, remote, name string }{
		{"https://github.com/demo/pack.git", "", "https://github.com/demo/pack.git", ""},
		{"git@github.com:demo/pack.git", "review", "git@github.com:demo/pack.git", "review"},
		{"demo/pack@review", "", "https://github.com/demo/pack.git", "review"},
		{"https://skills.sh/demo/pack/review", "", "https://github.com/demo/pack.git", "review"},
		{"npx -y skills add demo/pack@review --skill review -g", "review", "https://github.com/demo/pack.git", "review"},
		{"bunx skills add demo/pack --skill=review --yes", "", "https://github.com/demo/pack.git", "review"},
	} {
		source, err := w.prepareInstall(tc.input, tc.filter, w.Root)
		if err != nil || source.target != tc.remote || source.filter != tc.name || source.repository != "pack" {
			t.Errorf("%q: %+v, %v", tc.input, source, err)
		}
	}
	for _, s := range []string{"npx skills add demo/pack@one --skill two", "   ", "npx skills add --skill", "https://skills.sh/../repo", "git@host::cmd"} {
		if _, err := w.prepareInstall(s, "", w.Root); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	put(t, w, "demo/pack/SKILL.md", "# local")
	local, err := w.prepareInstall("demo/pack", "", w.Root)
	if err != nil || local.repository != "" || local.target != filepath.Join(w.Root, "demo", "pack") {
		t.Fatal(local, err)
	}
}
