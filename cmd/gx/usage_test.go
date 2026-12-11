package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"gx/internal/gateway"
	"os"
	"path/filepath"
	"testing"
)

func TestUnsignedUsageAndArguments(t *testing.T) {
	root := filepath.Join(t.TempDir(), "profile")
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct {
		args         []string
		period, code string
	}{
		{[]string{"--json"}, "month", ""},
		{[]string{"--period=7d", "--json"}, "7d", ""},
		{[]string{"--json", "--"}, "month", ""},
		{[]string{"--period=bad", "--period=today", "--json"}, "", "InvalidUsageArgs"},
		{[]string{"--period", "bad", "--json"}, "", "InvalidUsageArgs"},
	} {
		var out bytes.Buffer
		err := usageCommand(context.Background(), root, "", tc.args, &out)
		if !errors.Is(err, errReported) {
			t.Fatal(err)
		}
		var r struct {
			Kind, Period, Status, Reason, Code string
			Schema                             int `json:"schema_version"`
		}
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.Kind != "usage" || r.Period != tc.period || r.Code != tc.code {
			t.Fatal(r)
		}
		if r.Code == "" && (r.Schema != 2 || r.Status != "unavailable" || r.Reason != "no_gateway_sign_in") {
			t.Fatal(r)
		}
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsigned command created profile", err)
	}
}

func TestGrokUsageCommand(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	login := fmt.Sprintf(`{"version":1,"account_id":"demo","access_token":"fixture","refresh_token":"demo-refresh","expires_at_ms":%d}`, time.Now().Add(time.Hour).UnixMilli())
	if err := gateway.WritePrivateFile(filepath.Join(root, "grok-auth.json"), []byte(login)); err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	failBilling := false
	settingsStatus := 200
	var paths []string
	http.DefaultTransport = editorTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "cli-chat-proxy.grok.com" || req.Header.Get("Authorization") != "Bearer fixture" || req.Header.Get("X-XAI-Token-Auth") != "xai-grok-cli" || req.Header.Get("x-grok-client-identifier") != "gx" || req.Header.Get("x-userid") != "demo" || req.Header.Get("ChatGPT-Account-ID") != "" {
			t.Fatal("incorrect Grok account request")
		}
		path := req.URL.RequestURI()
		paths = append(paths, path)
		status := 200
		var body string
		switch path {
		case "/v1/billing?format=credits":
			if failBilling {
				status = 503
			}
			body = `{"config":{"creditUsagePercent":63.4,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":"2026-10-15T00:00:00Z"},"productUsage":[{"product":"PRODUCT_GROK_BUILD","usagePercent":41.2}],"prepaidBalance":{"val":"-1250"},"onDemandUsed":{"val":300},"onDemandCap":{"val":10000}}}`
		case "/v1/settings":
			status = settingsStatus
			body = `{"subscription_tier_display":"SuperGrok Heavy","on_demand_enabled":true}`
		default:
			t.Fatal("unexpected request", path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	var out bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		return usageCommand(context.Background(), root, "grok", args, &out)
	}
	if err := run("--json", "--period", "7d"); err != nil {
		t.Fatal(err)
	}
	var r gateway.UsageReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Status != "ready" || r.Source != "grok" || r.Period != "7d" || r.Grok == nil || *r.Grok.Prepaid != 1250 || *r.Grok.Used != 63.4 || *r.Grok.Period != "weekly" || *r.Grok.Settings.Plan != "SuperGrok Heavy" || len(r.Grok.Products) != 1 || r.Grok.Products[0].Name != "grok build" || len(paths) != 2 {
		t.Fatal(out.String())
	}
	if err := run(); err != nil || !strings.Contains(out.String(), "$3.00 of $100.00 this month") {
		t.Fatal(err, out.String())
	}
	failBilling = true
	if err := run(); !errors.Is(err, errReported) || !strings.Contains(out.String(), "Grok error") || !strings.Contains(out.String(), "SuperGrok Heavy") {
		t.Fatal(err, out.String())
	}
	failBilling = false
	settingsStatus = 403
	if err := run(); err != nil || !strings.Contains(out.String(), "63% of the weekly allowance") || !strings.Contains(out.String(), "SuperGrok Heavy") {
		t.Fatal(err, out.String())
	}
}
