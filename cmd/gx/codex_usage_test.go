package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type codexUsageFixture struct{}

func (codexUsageFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "chatgpt.com" || r.Header.Get("Authorization") != "Bearer fixture-codex" || r.Header.Get("ChatGPT-Account-ID") != os.Getenv("GX_USAGE_ACCOUNT") {
		return nil, fmt.Errorf("unexpected account or endpoint")
	}
	now := time.Now().UTC()
	body := ""
	status := 200
	switch r.URL.Path {
	case "/backend-api/wham/usage":
		body = `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_after_seconds":7200},"secondary_window":{"used_percent":18,"limit_window_seconds":604800}},"credits":{"balance":"12.40","has_credits":true}}`
		if os.Getenv("GX_CODEX_USAGE_FIXTURE") == "refused" {
			status = 401
		}
	case "/backend-api/wham/profiles/me":
		body = fmt.Sprintf(`{"profile":{"display_name":"samdoe"},"stats":{"lifetime_tokens":9000000,"daily_usage_buckets":[{"start_date":%q,"tokens":40000},{"start_date":%q,"tokens":60000}]}}`, now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly))
	case "/backend-api/wham/usage/daily-token-usage-breakdown":
		if r.URL.Query().Get("start_date") != now.AddDate(0, 0, 1-max(now.Day(), 7)).Format(time.DateOnly) {
			return nil, fmt.Errorf("wrong date range")
		}
		body = fmt.Sprintf(`{"data":[{"date":%q,"models":[{"model":"large","speed":"fast","credits":7},{"model":"small","credits":3}],"product_surface_usage_values":{"desktop_app":1,"work_desktop":3,"cli":6}}]}`, now.Format(time.DateOnly))
	default:
		return nil, fmt.Errorf("unexpected path")
	}
	if os.Getenv("GX_CODEX_USAGE_FIXTURE") == "limits-only" && !strings.HasSuffix(r.URL.Path, "/wham/usage") {
		status = 503
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestCodexUsageCLI(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(account, mode string, jsonMode bool) string {
		t.Helper()
		cred := fmt.Sprintf(`{"access_token":"fixture-codex","refresh_token":"fixture-refresh","account_id":%q,"expires_at":%q}`, account, time.Now().Add(time.Hour).Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(root, "codex-auth.json"), []byte(cred), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"-test.run=^TestAskProcess$", "--", "-provider", "codex", "usage", "--period", "today"}
		if jsonMode {
			args = append(args, "--json")
		}
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "GX_CODEX_USAGE_FIXTURE="+mode, "GX_USAGE_ACCOUNT="+account, "GX_BASE_URL=http://unused.invalid")
		b, err := cmd.CombinedOutput()
		if (err != nil) != (mode == "refused") || strings.Contains(string(b), "fixture-codex") {
			t.Fatal(err, string(b))
		}
		return string(b)
	}
	out := run("a", "ready", false)
	for _, want := range []string{"Codex usage from ChatGPT for samdoe", "40000 today, 100000 7d", "9000000 lifetime", "large fast 70.0%, small standard 30.0%", "cli 60.0%, desktop app 40.0%", "Plan          pro", "Credits       12.40", "(5h window): 42% used", "(168h window): 18% used"} {
		if !strings.Contains(out, want) {
			t.Fatal(want, out)
		}
	}
	// Optional service failures preserve the account's last activity while limits refresh.
	if out := run("a", "limits-only", false); !strings.Contains(out, "for samdoe") || !strings.Contains(out, "large fast 70.0%") {
		t.Fatal(out)
	}
	if out := run("new", "limits-only", false); !strings.Contains(out, "Plan          pro") || strings.Contains(out, "samdoe") {
		t.Fatal(out)
	}
	for _, account := range []string{"a", "b"} {
		var report struct {
			Source, Status, Reason string
			Codex                  *struct{ Plan string }
		}
		if err := json.Unmarshal([]byte(run(account, "refused", true)), &report); err != nil {
			t.Fatal(err)
		}
		if report.Source != "chatgpt" || report.Status != "failed" || report.Reason != "refused" || (report.Codex != nil) != (account == "a") {
			t.Fatal(report)
		}
	}
}
