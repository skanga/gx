package session

import (
	"testing"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/workspace"
)

func TestPermissionChangeForkAndRestart(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	requireOK(t, err)
	defer s.Close()
	prepare := func(decision string) PermissionChange {
		c, err := s.PrepareRule(permissions.CommandKey("echo hello", repo, "foreground"), "shell.run echo hello", decision)
		requireOK(t, err)
		return c
	}
	turn := func() {
		requireOK(t, s.Append(model.Message{Role: "user", Content: "hi"}))
		requireOK(t, s.Append(model.Message{Role: "assistant", Content: "hello"}))
	}
	forkDecision := func(want string) {
		t.Helper()
		result, err := ForkID(root, repo, s.ID())
		requireOK(t, err)
		f, err := OpenID(root, repo, result.ForkID)
		requireOK(t, err)
		defer f.Close()
		if got := f.RuleDecision(permissions.CommandKey("echo hello", repo, "foreground")); got != want {
			t.Fatalf("fork got %q want %q", got, want)
		}
	}
	allow := prepare("allow")
	requireOK(t, allow.Apply())
	if got := s.SavedID(); got != "" {
		t.Fatalf("rule alone published empty session %s", got)
	}
	if err := allow.Apply(); err == nil {
		t.Fatal("accepted stale insert")
	}
	turn()
	revoke, err := s.PrepareRevokeRule(1)
	requireOK(t, err)
	requireOK(t, prepare("deny").Apply())
	if err := revoke.Apply(); err == nil {
		t.Fatal("accepted stale revocation")
	}
	forkDecision("allow")
	turn()
	revoke, err = s.PrepareRevokeRule(1)
	requireOK(t, err)
	requireOK(t, revoke.Apply())
	forkDecision("deny")
	id := s.ID()
	s.Close()
	s, err = OpenID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	if len(s.SavedPermissionRules()) != 0 {
		t.Fatal("revoked rule reappeared")
	}
	requireOK(t, prepare("allow").Apply())
	if rules := s.SavedPermissionRules(); len(rules) != 1 || rules[0].ID != 4 {
		t.Fatalf("rule generations lost: %+v", rules)
	}
	forkDecision("deny")
}

func TestSavedURLRuleRequiresIdenticalRequestAfterReopen(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	requireOK(t, err)
	defer s.Close()
	if _, err := s.PrepareRule(permissions.ExactKey{Kind: "command", Canonical: "opaque"}, "shell", "allow"); err == nil {
		t.Fatal("accepted an unstructured new command identity")
	}
	key := func(raw, domain string) permissions.ExactKey {
		t.Helper()
		k, ok := permissions.ExactActionKey(&workspace.Action{Call: model.Call{Name: "web_fetch", Arguments: raw}, Target: domain})
		if !ok {
			t.Fatal("missing fetch identity")
		}
		return k
	}
	const raw = `{"url":"https://example.org/docs"}`
	const domain = "domain:example.org"
	allow, err := s.PrepareRule(key(raw, domain), "fetch docs", "allow")
	requireOK(t, err)
	requireOK(t, allow.Apply())
	requireOK(t, s.Append(model.Message{Role: "user", Content: "docs"}))
	id := s.ID()
	requireOK(t, s.Close())
	reopened, err := OpenID(root, repo, id)
	requireOK(t, err)
	defer reopened.Close()
	if reopened.RuleDecision(key(raw, domain)) != "allow" {
		t.Fatal("lost URL grant")
	}
	for _, other := range []permissions.ExactKey{
		key(raw, "domain:other.org"), key(`{"url":"https://example.org/private"}`, domain), key(`{"url": "https://example.org/docs"}`, domain),
	} {
		if reopened.RuleDecision(other) != "" {
			t.Fatal("URL grant expanded across requests")
		}
	}
}
