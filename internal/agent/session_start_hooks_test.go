package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func TestSessionStartAcrossTurnsAndRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	ctx := context.Background()
	a, root := newTestAgent(t, "auto")
	a.Profile, a.HookSurface = root, "ask"
	t.Setenv("AI_AGENT", "")
	doc := `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"cat >> starts; echo >> starts; echo fresh"}]},{"matcher":"resume","hooks":[{"type":"command","command":"cat >> starts; echo >> starts; echo reopened"}]}]}}`
	for name, content := range map[string]string{"hooks.json": doc, "settings.json": `{"experimental":{"hooks":true}}`} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := profile.ChangeHookTrust(ctx, root, a.Workspace.Root, true); err != nil {
		t.Fatal(err)
	}
	want := "fresh"
	p := turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		count := 0
		for i, m := range h {
			if strings.Contains(m.Content, "<hook-context") {
				count++
				if i != 1 || m.Role != "system" || m.Content != "<hook-context event=\"SessionStart\">\n"+want+"\n</hook-context>" {
					t.Fatalf("unexpected context at %d: %#v", i, m)
				}
			}
		}
		if (want != "" && count != 1) || (want == "" && count != 0) {
			t.Fatalf("context count %d for %q", count, want)
		}
		return model.Message{Role: "assistant", Content: "ok"}, nil
	})
	a.Provider = p
	for _, prompt := range []string{"first", "second"} {
		if err := a.Run(ctx, prompt); err != nil {
			t.Fatal(err)
		}
	}
	id := a.Session.ID()
	a.Session.Close()
	s, err := session.OpenID(root, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reopened := &Agent{Session: s, Profile: root, Workspace: a.Workspace, Mode: a.Mode, HookSurface: "ask", Print: a.Print, Provider: p}
	want = "reopened"
	if err := reopened.Run(ctx, "third"); err != nil {
		t.Fatal(err)
	}
	want = ""
	reopened.Session = session.NewEphemeral(a.Workspace.Root)
	defer reopened.Session.Close()
	if err := reopened.Run(ctx, "ephemeral"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(a.Workspace.Root, "starts"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"source":"startup"`) || !strings.Contains(lines[1], `"source":"resume"`) {
		t.Fatal(string(raw))
	}
}

func TestHeldHooksNoticeChangesWithoutSavedSession(t *testing.T) {
	a, root := newTestAgent(t, "ask")
	a.Session.Close()
	a.Session = session.NewEphemeral(a.Workspace.Root)
	a.Profile, a.HookSurface = root, "ask"
	t.Setenv("AI_AGENT", "")
	dir := filepath.Join(a.Workspace.Root, ".gx")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "hooks.json")
	doc := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo first"}]}]}}`
	if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var notices []string
	a.HookNotice = func(level, text string) { notices = append(notices, level+" "+text) }
	ctx := context.Background()
	a.sessionStart(ctx)
	a.sessionStart(ctx)
	if len(notices) != 1 || !strings.Contains(notices[0], "info This folder has 1 hook") || !strings.Contains(notices[0], "gx hook trust") {
		t.Fatal(notices)
	}
	if _, err := profile.ChangeHookTrust(ctx, root, a.Workspace.Root, true); err != nil {
		t.Fatal(err)
	}
	a.sessionStart(ctx)
	if err := os.WriteFile(path, []byte(strings.Replace(doc, "echo first", "echo second", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	a.sessionStart(ctx)
	a.sessionStart(ctx)
	if len(notices) != 2 || !strings.Contains(notices[1], "warning Hooks in") || !strings.Contains(notices[1], "changed since you trusted") {
		t.Fatal(notices)
	}
}
