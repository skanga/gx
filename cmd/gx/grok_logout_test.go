package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gx/internal/gateway"
)

func TestGrokSignOutRevokesAfterLocalDeletionAndRetries(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	path := filepath.Join(root, "grok-auth.json")
	queue := filepath.Join(root, "grok-revocations.json")
	store := func() {
		t.Helper()
		if err := gateway.WritePrivateFile(path, []byte(`{"version":1,"account_id":"demo","access_token":"old","refresh_token":"refresh-fixture","expires_at_ms":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	store()
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	calls := 0
	http.DefaultTransport = editorTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "POST" || req.URL.String() != "https://auth.x.ai/oauth2/revoke" || req.FormValue("token") != "refresh-fixture" || req.FormValue("client_id") != "b1a00492-073a-47ea-816f-4c329264a828" || len(req.PostForm) != 2 {
			t.Fatal("incorrect revocation request")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("attempted remote revocation before local deletion")
		}
		items, err := gateway.LoadPendingTokens(queue)
		if err != nil || len(items) != 1 || items[0].Token != "refresh-fixture" {
			t.Fatal("refresh token was not queued before request")
		}
		status := 200
		if calls == 1 {
			status = 503
		}
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})
	if handled, err := gatewayLogin([]string{"logout", "grok"}, t.TempDir(), nil); !handled || err != nil || calls != 1 {
		t.Fatal(handled, err, calls)
	}
	if err := gateway.RetryGrokSignOuts(context.Background()); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	if _, err := os.Stat(queue); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("confirmed revocation remained in queue")
	}
	store()
	if _, err := gateway.KeepPendingToken(queue, "refresh-fixture"); err != nil {
		t.Fatal(err)
	}
	if err := gateway.RetryGrokSignOuts(context.Background()); err != nil || calls != 2 {
		t.Fatal("retried a current grant", err, calls)
	}
}
