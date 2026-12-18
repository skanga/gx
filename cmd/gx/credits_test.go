package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

type creditsFixture struct{}

func (creditsFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer credits-test" || r.URL.String() != "http://localhost:5317/coding-agent/v1/credits" {
		return nil, fmt.Errorf("unexpected credits request")
	}
	body := `{"balance":"12.50","total_used":"4.50","used":"wrong","token_pass":{"remaining":"79.92906","resets_at":"2026-12-05T08:00:00.000Z"}}`
	status := 200
	if os.Getenv("GX_CREDITS_FIXTURE") == "empty-pass" {
		body = `{"token_pass":{"remaining":null}}`
	}
	if os.Getenv("GX_CREDITS_FIXTURE") == "denied" {
		status = 403
		body = `{"error":{"code":"credit_card_required","message":"Buy credits to use AI Gateway."}}`
	}
	if os.Getenv("GX_CREDITS_FIXTURE") == "restricted" {
		status = 403
		body = `{"error":{"type":"no_providers_available","message":"Key credits-test rejected. Providers considered: wafer.\u001b[31m"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func TestCreditsCLI(t *testing.T) {
	for _, mode := range []string{"text", "json", "denied", "restricted"} {
		args := []string{"-test.run=^TestAskProcess$", "--", "credits"}
		if mode != "text" {
			args = append(args, "--json")
		}
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_CREDITS_FIXTURE="+mode, "GX_GATEWAY_BASE_URL=http://localhost:5317", "VERCEL_OIDC_TOKEN=", "AI_GATEWAY_API_KEY=credits-test")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if (err != nil) != (mode == "denied" || mode == "restricted") || stderr.Len() > 0 {
			t.Fatalf("%s: %v %s %s", mode, err, stderr.String(), out)
		}
		if mode == "text" {
			want := "[credits] balance=12.50\n[credits] used=4.50\n[credits] token_pass_remaining=79.92906\n[credits] token_pass_resets_at=2026-12-05T08:00:00.000Z\n"
			if string(out) != want {
				t.Fatalf("text: %q", out)
			}
		} else {
			var v struct {
				Kind, Used, Error string
				TokenPass         struct{ Remaining string } `json:"token_pass"`
			}
			if json.Unmarshal(out, &v) != nil || v.Kind != "credits" {
				t.Fatalf("json: %s", out)
			}
			if mode == "restricted" && (!strings.Contains(v.Error, "Provider: wafer · no_providers_available: Key [redacted] rejected.") || strings.ContainsAny(v.Error, "\x1b\n") || strings.Contains(v.Error, "credits-test")) {
				t.Fatalf("restricted: %q", v.Error)
			}
			if mode == "denied" && v.Error != "API access denied · HTTP 403 · credit_card_required: Buy credits to use AI Gateway." || mode == "json" && (v.Used != "4.50" || v.TokenPass.Remaining != "79.92906") {
				t.Fatalf("%s: %s", mode, out)
			}
		}
	}
}

func TestBalanceOutputStreams(t *testing.T) {
	for _, tc := range []struct {
		mode           string
		args           []string
		code           int
		stdout, stderr string
	}{
		{"denied", []string{"--"}, 1, "", "[credits] error: API access denied · HTTP 403 · credit_card_required: Buy credits to use AI Gateway.\n"},
		{"empty-pass", nil, 0, "", ""},
		{"text", []string{"--jso"}, 2, "", "gx credits: unknown flag --jso (did you mean --json?)\nusage: gx credits [--json]\n"},
		{"text", []string{"--json", "--", "--help"}, 0, creditsHelp + "\n", ""},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "balance"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir(), "GX_CREDITS_FIXTURE="+tc.mode, "GX_GATEWAY_BASE_URL=http://localhost:5317", "VERCEL_OIDC_TOKEN=", "AI_GATEWAY_API_KEY=credits-test")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if cmd.ProcessState.ExitCode() != tc.code || string(out) != tc.stdout || stderr.String() != tc.stderr {
			t.Fatalf("balance %v (%s): %v, stdout=%q stderr=%q", tc.args, tc.mode, err, out, stderr.String())
		}
	}
}
