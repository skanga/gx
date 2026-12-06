package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func promptHookFixture(t *testing.T, command string) (*Agent, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	a, root := newTestAgent(t, "auto")
	a.Profile, a.HookSurface = root, "ask"
	t.Setenv("AI_AGENT", "")
	doc, err := json.Marshal(map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]string{"id": "submit", "type": "command", "command": command}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "hooks.json"), doc, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = profile.ChangeHookTrust(context.Background(), root, a.Workspace.Root, true); err != nil {
		t.Fatal(err)
	}
	return a, root
}

func TestPromptRewriteAndContextReplay(t *testing.T) {
	const command = `cat >> prompts; echo >> prompts; echo '{"hookSpecificOutput":{"updatedPrompt":"rewritten prompt","additionalContext":"keep this context"}}'`
	a, root := promptHookFixture(t, command)
	const note = "<hook-context event=\"UserPromptSubmit\">\nkeep this context\n</hook-context>"
	var first []model.Message
	sends := 0
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		if h[len(h)-2].Content != "rewritten prompt" || h[len(h)-1].Role != "user" || h[len(h)-1].Content != note {
			t.Fatal(h)
		}
		if sends == 0 {
			first = h
		} else if !reflect.DeepEqual(h[:len(first)], first) {
			t.Fatal("saved prefix changed", h, first)
		}
		sends++
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	ctx := context.Background()
	if err := a.Run(ctx, "original prompt"); err != nil {
		t.Fatal(err)
	}
	id := a.Session.ID()
	a.Session.Close()
	var err error
	a.Session, err = session.OpenID(root, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(ctx, "second prompt"); err != nil {
		t.Fatal(err)
	}
	if a.Session.TurnCount() != 2 || sends != 2 {
		t.Fatal(sends, a.Session.TurnCount())
	}
	data, err := os.ReadFile(filepath.Join(a.Workspace.Root, "prompts"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatal(lines)
	}
	for i, want := range []string{"original prompt", "second prompt"} {
		var input struct {
			Prompt string
			Event  string `json:"hook_event_name"`
		}
		if json.Unmarshal([]byte(lines[i]), &input) != nil || input.Prompt != want || input.Event != "UserPromptSubmit" {
			t.Fatal(lines[i])
		}
	}
}

func TestPromptBlockCreatesNoTurn(t *testing.T) {
	for _, cmd := range []string{`echo 'guard denied' >&2; exit 2`, `echo '{"continue":false,"stopReason":"guard denied"}'`} {
		a, _ := promptHookFixture(t, cmd)
		a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
			t.Fatal("blocked prompt sent")
			return model.Message{}, nil
		})
		var notices []string
		a.HookNotice = func(level, text string) { notices = append(notices, level+" "+text) }
		if err := a.Run(context.Background(), "blocked"); !errors.Is(err, ErrPromptBlocked) {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(notices, []string{"warning A hook blocked this prompt: guard denied"}) || len(a.Session.Messages()) != 0 || a.Session.HasPendingTurn() {
			t.Fatal(notices, a.Session.Messages())
		}
	}
}

func TestPromptSubmitSkipsRecoveredRequest(t *testing.T) {
	a, _ := promptHookFixture(t, "echo unexpected > ran; exit 2")
	if err := a.Session.BeginTurn(model.Message{Role: "user", Content: "saved", ContextNote: "saved context"}, "system", true); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.SuspendRequest("system", model.TurnSummary{}); err != nil {
		t.Fatal(err)
	}
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		if h[len(h)-1].Content != "saved context" || h[len(h)-2].Content != "saved" {
			t.Fatal(h)
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	if err := a.ResumeRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.Workspace.Root, "ran")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
