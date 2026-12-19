package googleauth

import (
	"context"
	"errors"
	"gx/internal/gateway"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDisconnectRetainsAndRetries(t *testing.T) {
	path := refreshFixture(t)
	dir := filepath.Dir(path)
	t.Setenv("GX_HOME", dir)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	count := 0
	c := &http.Client{Transport: refreshTransport(func(r *http.Request) (*http.Response, error) {
		count++
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Error("sent before deleting local account")
		}
		if err := r.ParseForm(); err != nil || len(r.PostForm) != 1 || r.PostForm.Get("token") != "old-refresh" || r.Method != "POST" || r.URL.String() != revokeEndpoint || r.Header.Get("DPoP") != "" {
			t.Error("incorrect revocation request")
		}
		status, body := 503, ""
		if count == 2 {
			status = 400
			body = `{"error":"invalid_token"}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	_, warning, err := disconnect(context.Background(), path, c)
	if err != nil || !strings.Contains(warning, "retry") || count != 1 {
		t.Fatal("missing retry after disconnect", err, warning)
	}
	queue := filepath.Join(dir, RevocationsFile)
	if _, err = os.Stat(queue); err != nil {
		t.Fatal(err)
	}
	if err = retryDisconnect(context.Background(), path, c); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(queue); !errors.Is(err, os.ErrNotExist) || count != 2 {
		t.Fatal("retry did not clear queue")
	}
	if err = retryDisconnect(context.Background(), path, c); err != nil || count != 2 {
		t.Fatal("repeated completed revocation")
	}
}

func TestRetryDisconnectSkipsLiveAndExpiredGrants(t *testing.T) {
	path := refreshFixture(t)
	queue := filepath.Join(filepath.Dir(path), RevocationsFile)
	now := time.Now()
	if err := gateway.SavePendingTokens(queue, []gateway.PendingToken{{Token: "old-refresh", Saved: now.UnixMilli()}, {Token: "expired", Saved: now.Add(-31 * 24 * time.Hour).UnixMilli()}}); err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: refreshTransport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected revocation"); return nil, nil })}
	if err := retryDisconnect(context.Background(), path, c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(queue); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale entries retained")
	}
	if r, err := loadRecord(path); err != nil || r.Active != "sub" {
		t.Fatal("lost active login")
	}
}

func TestCancelledExchangeRetainsOnlyUnusedGrantForRevocation(t *testing.T) {
	for _, token := range []string{"new-refresh", "old-refresh"} {
		t.Run(token, func(t *testing.T) {
			path := refreshFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			result := &exchangeResult{Account: &account{RefreshToken: token}}
			if err := saveExchange(ctx, path, result); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			queue := filepath.Join(filepath.Dir(path), RevocationsFile)
			items, err := gateway.LoadPendingTokens(queue)
			if err != nil || len(items) != 1 || items[0].Token != token {
				t.Fatal("discarded grant missing from queue", err)
			}
			calls := 0
			client := &http.Client{Transport: refreshTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.FormValue("token") != "new-refresh" {
					t.Fatal("revoking a saved session")
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})}
			if err := retryDisconnect(context.Background(), path, client); err != nil {
				t.Fatal(err)
			}
			if (calls == 1) != (token == "new-refresh") {
				t.Fatal("incorrect revocation count", calls)
			}
			record, err := loadRecord(path)
			if err != nil || record.Accounts[record.Active].RefreshToken != "old-refresh" {
				t.Fatal("existing login changed", err)
			}
		})
	}
}

func TestMalformedGrantPreservesPendingRevocations(t *testing.T) {
	queue := filepath.Join(t.TempDir(), RevocationsFile)
	if _, err := enqueueRevocation(queue, "pending"); err != nil {
		t.Fatal(err)
	}
	if _, err := enqueueRevocation(queue, "invalid\n"); !errors.Is(err, errInvalidResponse) {
		t.Fatal(err)
	}
	items, err := gateway.LoadPendingTokens(queue)
	if err != nil || len(items) != 1 || items[0].Token != "pending" {
		t.Fatal("pending grant lost", err)
	}
}

func TestGoogleRecordsRejectAdditionalHardLinks(t *testing.T) {
	path := refreshFixture(t)
	dir := filepath.Dir(path)
	queue := filepath.Join(dir, RevocationsFile)
	if err := gateway.SavePendingTokens(queue, []gateway.PendingToken{{Token: "fixture", Saved: time.Now().UnixMilli()}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, queue} {
		if err := os.Link(p, p+".link"); err != nil {
			t.Skipf("filesystem cannot hard-link fixtures: %v", err)
		}
	}
	if _, err := loadRecord(path); err == nil {
		t.Fatal("accepted linked Google session")
	}
	if _, err := gateway.LoadPendingTokens(queue); err == nil {
		t.Fatal("accepted linked revocation queue")
	}
}
