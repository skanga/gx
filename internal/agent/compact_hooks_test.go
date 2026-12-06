package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestCompactionHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	a, storage := newTestAgent(t, "auto")
	a.Profile = storage
	a.HookSurface = "acp"
	t.Setenv("AI_AGENT", "")
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.Workspace.Root, ".gx")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "saved one"}, {Role: "user", Content: "second"}, {Role: "assistant", Content: "saved two"}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	write := func(pre string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"hooks": map[string]any{"PreCompact": []any{map[string]any{"matcher": "manual", "hooks": []any{map[string]any{"type": "command", "id": "before", "command": pre}}}}, "PostCompact": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "cat > post.json"}}}}}})
		if err := os.WriteFile(filepath.Join(dir, "hooks.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	trust := func() {
		t.Helper()
		if _, err := profile.ChangeHookTrust(context.Background(), storage, a.Workspace.Root, true); err != nil {
			t.Fatal(err)
		}
	}
	var requests int
	a.Provider = turnFunc(func(ctx context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		requests++
		if !strings.Contains(h[0].Content, "Keep file names") {
			t.Fatal(h)
		}
		return model.Message{Role: "assistant", Content: "saved notes"}, nil
	})
	var notice string
	a.HookNotice = func(level, msg string) { notice = msg }
	write("echo 'Blocked by policy' >&2; exit 2")
	trust()
	check := func(want string) {
		t.Helper()
		if changed, err := a.Compact(context.Background(), ""); changed || !errors.Is(err, ErrCompactHookBlocked) || requests != 0 || !strings.Contains(notice, want) {
			t.Fatal(changed, err, requests, notice)
		}
		if _, err := os.Stat(filepath.Join(a.Workspace.Root, "post.json")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	check("Blocked by policy")
	write("printf 'Keep file names'")
	check("changed since you trusted")
	trust()
	if changed, err := a.Compact(context.Background(), ""); !changed || err != nil || requests != 1 {
		t.Fatal(changed, err, requests)
	}
	raw, err := os.ReadFile(filepath.Join(a.Workspace.Root, "post.json"))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Event   string `json:"hook_event_name"`
		Surface string `json:"fx_surface"`
		Trigger string
		Removed int `json:"removed_turns"`
		Bytes   int `json:"summary_bytes"`
	}
	if err = json.Unmarshal(raw, &payload); err != nil || payload.Event != "PostCompact" || payload.Surface != "acp" || payload.Trigger != "manual" || payload.Removed != 1 || payload.Bytes != len("saved notes") {
		t.Fatal(payload, err)
	}
}

func TestPreCompactOptInTrustAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	a, storage := newTestAgent(t, "auto")
	a.Profile = storage
	a.HookSurface = "interactive"
	t.Setenv("AI_AGENT", "")
	dir := filepath.Join(a.Workspace.Root, ".gx")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const document = `{"hooks":{"PreCompact":[{"hooks":[{"id":"pause","type":"command","command":"echo started > marker; sleep 30","on_failure":"block"}]}]}}`
	if err := os.WriteFile(filepath.Join(dir, "hooks.json"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(storage, "settings.json")
	enable := func(enabled bool) {
		t.Helper()
		if err := os.WriteFile(settings, []byte(fmt.Sprintf(`{"experimental":{"hooks":%t}}`, enabled)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	skip := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if _, err := a.compactHooks(ctx, "PreCompact", "manual", 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(a.Workspace.Root, "marker")); !os.IsNotExist(err) {
			t.Fatal("unexpected hook execution", err)
		}
	}
	enable(true)
	skip()
	if _, err := profile.ChangeHookTrust(context.Background(), storage, a.Workspace.Root, true); err != nil {
		t.Fatal(err)
	}
	if err := profile.SetHookDisabled(context.Background(), storage, a.Workspace.Root, "pause", true); err != nil {
		t.Fatal(err)
	}
	skip()
	if err := profile.SetHookDisabled(context.Background(), storage, a.Workspace.Root, "pause", false); err != nil {
		t.Fatal(err)
	}
	enable(false)
	skip()
	enable(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := a.compactHooks(ctx, "PreCompact", "manual", 0, 0); done <- err }()
	timeout := time.After(4 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(a.Workspace.Root, "marker")); err == nil {
			break
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case err := <-done:
			t.Fatal("hook exited before cancellation", err)
		case <-timeout:
			t.Fatal("hook did not start")
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not stop the running hook")
	}
}
