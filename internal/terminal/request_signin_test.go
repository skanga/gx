package terminal

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/provider"
	"gx/internal/session"
)

func TestWaitingTurnPicksUpCodexSignIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex-auth.json")
	term := Terminal{questions: make(chan question), NewProvider: func(name string) *provider.Client {
		if name != "codex" {
			t.Errorf("unexpected provider %s", name)
		}
		return &provider.Client{AuthPath: path}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	retry := session.RequestRetry{Cause: "sign_in", SignInProvider: "codex", SignInRetryAt: time.Now().Add(3 * time.Minute).UnixMilli()}
	go func() { result <- term.askRequestRecovery(ctx, "", retry) }()
	select {
	case q := <-term.questions:
		if !strings.Contains(q.batch.entries[0].Text, "waiting for Codex sign-in") {
			t.Fatal(q.batch.entries[0].Text)
		}
	case <-ctx.Done():
		t.Fatal("missing sign-in question")
	}
	data, err := json.Marshal(map[string]any{"access_token": "new", "refresh_token": "refresh", "account_id": "account", "expires_at": time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("replacement did not resume turn: %v", err)
	}
}
