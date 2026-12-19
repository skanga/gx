package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
	"gx/internal/googleauth"
	"gx/internal/model"
	"gx/internal/profile"
)

func TestGoogleToolRoundTrip(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	if _, err := gateway.StoreGeminiKey(context.Background(), func() ([]byte, error) { return []byte("fixture"), nil }); err != nil {
		t.Fatal(err)
	}
	count := 0
	c := Client{Protocol: "google", Model: "gemini-4-hydrogen", HTTP: &http.Client{Transport: googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://generativelanguage.googleapis.com/v1beta/interactions" || r.Method != "POST" || r.Header.Get("x-goog-api-key") != "fixture" || r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected Google request: %s %s", r.Method, r.URL)
		}
		var body struct {
			Model         string
			Stream, Store bool
			Input         []struct {
				Type, Signature, Name string
				Result                struct{ Content string }
			}
			Tools []struct{ Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Model != "gemini-4-hydrogen" || !body.Stream || body.Store || len(body.Tools) != 1 || body.Tools[0].Name != "lookup" {
			t.Fatalf("unexpected body: %+v", body)
		}
		file := "tool"
		count++
		if count == 2 {
			file = "text"
			if len(body.Input) != 4 || body.Input[1].Signature != "sig-step-0" || body.Input[2].Type != "function_call" || body.Input[3].Name != "lookup" || body.Input[3].Result.Content != "value of alpha is beta" {
				t.Fatalf("lost replay: %+v", body.Input)
			}
		}
		data, err := os.Open("testdata/google-" + file + ".sse")
		return &http.Response{StatusCode: 200, Body: data}, err
	})}}
	history := []model.Message{{Role: "user", Content: "look up alpha"}}
	tools := []model.Tool{{Name: "lookup", Parameters: object{"type": "object"}}}
	msg, err := c.Turn(context.Background(), history, tools, nil)
	if err != nil || len(msg.Calls) != 1 || msg.Calls[0].ID != "call_1" || msg.Calls[0].Arguments != `{"key":"alpha"}` {
		t.Fatalf("first reply: %+v %v", msg, err)
	}
	// The next turn may come after the session has been reopened.
	saved, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var resumed model.Message
	if err = json.Unmarshal(saved, &resumed); err != nil {
		t.Fatal(err)
	}
	history = append(history, resumed, model.Message{Role: "tool", ToolCallID: resumed.Calls[0].ID, Content: "value of alpha is beta"})
	var streamed strings.Builder
	msg, err = c.Turn(context.Background(), history, tools, func(s string) { streamed.WriteString(s) })
	if err != nil || msg.Content != "alpha is beta" || streamed.String() != msg.Content || msg.Usage == nil || *msg.Usage.Input != 23 {
		t.Fatalf("second reply: %+v %v", msg, err)
	}
}
func TestGoogleMissingKey(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	c := Client{Protocol: "google", Model: "gemini-4-hydrogen", HTTP: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("contacted Google without a key")
		return nil, io.EOF
	})}}
	_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "GEMINI_API_KEY") {
		t.Fatal(err)
	}
}
func TestGoogleDailyLimitStopsTurn(t *testing.T) {
	c := Client{Protocol: "google", Model: "gemini-4-hydrogen", APIKey: "fixture", HTTP: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"19104"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"too_many_requests","message":"You've reached today's AI Ultra limit for gemini-4-hydrogen in third-party apps."}}`))}, nil
	})}}
	_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hi"}}, nil, nil)
	f, ok := err.(*GoogleDailyLimit)
	if !ok || f.Model != c.Model || f.Plan || f.FailureKind() != "quota_exhausted" || err.Error() != "Daily limit reached for gemini-4-hydrogen; resets in 5 h 18 min. Switch models or try again after reset." {
		t.Fatal(err)
	}
}

func TestGoogleStreamRecovery(t *testing.T) {
	const created = `{"event_type":"interaction.created","interaction":{"id":"i"}}`
	const start = `{"event_type":"step.start","index":0,"step":{"type":"function_call","id":"c","name":"read_file","arguments":{}}}`
	const partial = `{"event_type":"step.delta","index":0,"delta":{"type":"arguments_delta","arguments":"{\"pa"}}`
	const stop = `{"event_type":"step.stop","index":0,"usage":{"total_input_tokens":21,"total_cached_tokens":3}}`
	const complete = `{"event_type":"interaction.completed","interaction":{"id":"i","status":"requires_action","usage":{"total_output_tokens":14}}}`
	const incomplete = `{"event_type":"interaction.completed","interaction":{"id":"i","status":"incomplete"}}`
	read := func(events ...string) (model.Message, error) {
		var wire strings.Builder
		for _, e := range events {
			wire.WriteString("data: " + e + "\n\n")
		}
		return readGoogleReply(strings.NewReader(wire.String()), nil, GoogleDefaultModel, true, context.Background(), nil, nil)
	}
	t.Run("length before step stop", func(t *testing.T) {
		m, err := read(created, start, partial, incomplete, "[DONE]")
		if !errors.Is(err, model.ErrOutputLimit) || m.OutputCut == nil || m.OutputCut.Skipped != 1 || m.OutputCut.FirstTool != "read_file" || len(m.Calls) != 0 {
			t.Fatalf("got %+v, %v", m, err)
		}
	})
	t.Run("length preserves preceding complete calls", func(t *testing.T) {
		next := strings.ReplaceAll(start, `"index":0`, `"index":1`)
		m, err := read(created, start, stop, next, strings.Replace(partial, `"index":0`, `"index":1`, 1), incomplete)
		if !errors.Is(err, model.ErrOutputLimit) || len(m.Calls) != 1 || m.Calls[0].ID != "c" || m.OutputCut == nil || m.OutputCut.Skipped != 1 {
			t.Fatalf("got %+v, %v", m, err)
		}
	})
	t.Run("malformed stopped call can be repaired", func(t *testing.T) {
		m, err := read(created, start, partial, stop, complete)
		if err != nil || len(m.Calls) != 1 || !strings.Contains(m.Calls[0].ArgumentError, "truncated") || m.Calls[0].Arguments != "{}" {
			t.Fatalf("got %+v, %v", m, err)
		}
		if u := m.Usage; u == nil || u.Input == nil || *u.Input != 21 || u.Output == nil || *u.Output != 14 || u.CacheRead == nil || *u.CacheRead != 3 {
			t.Fatal(m.Usage)
		}
	})
	t.Run("contradictory completion", func(t *testing.T) {
		for _, events := range [][]string{{created, start, stop, complete, complete}, {created, start, stop, strings.Replace(complete, `"id":"i"`, `"id":"different"`, 1)}} {
			if _, err := read(events...); !errors.Is(err, errInvalid) {
				t.Fatalf("got %v", err)
			}
		}
	})
	t.Run("stream failure preserves retry cause", func(t *testing.T) {
		for code, cause := range map[string]string{"rate_limit_exceeded": "rate_limited", "gateway_timeout": "server"} {
			_, err := read(created, `{"event_type":"error","error":{"code":"`+code+`","message":"echoed-fixture-key"}}`)
			var retry *model.RetryFailure
			if !errors.As(err, &retry) || retry.Cause != cause || strings.Contains(err.Error(), "fixture-key") {
				t.Fatal(err)
			}
		}
	})
}

func TestGeminiRateLimitBackoff(t *testing.T) {
	for _, tc := range []struct {
		body, header string
		label, delay uint64
	}{
		{`{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"2.01s"}]}}`, "9", 3, 9},
		{`{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"2.01s"}]}}`, "", 3, 3},
		{"unreadable", "", 15, 15},
		{"unreadable", "4", 4, 4},
	} {
		err := googleResponseFailure(&http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {tc.header}}}, []byte(tc.body), "fixture", "", false)
		var retry *model.RetryFailure
		if !errors.As(err, &retry) || retry.After != time.Duration(tc.delay)*time.Second || retry.Error() != fmt.Sprintf("Rate limited by Gemini; retry in %d s.", tc.label) {
			t.Fatal(err)
		}
	}
}

func TestGoogleHTTPRefusals(t *testing.T) {
	for _, tc := range []struct {
		status             int
		body, kind, notice string
	}{
		{400, `{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`, "forbidden", "gx login google --api-key"},
		{400, `{"error":{"message":"User location is not supported."}}`, "invalid_request", "current location"},
		{400, `{"error":{"message":"Stored interactions are unavailable."}}`, "invalid_request", "stateless mode"},
		{403, `{"error":{"message":"test \u0066ixture-key refused"}}`, "forbidden", "test [redacted] refused"},
		{403, `{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED"}]}}`, "forbidden", "disabled for this Google project"},
		{404, `{}`, "provider_error", "not allowlisted"},
	} {
		c := Client{Protocol: "google", Model: GoogleDefaultModel, APIKey: "fixture-key", HTTP: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}}
		_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil)
		var failure interface{ FailureKind() string }
		if !errors.As(err, &failure) || failure.FailureKind() != tc.kind || !strings.Contains(err.Error(), tc.notice) || strings.Contains(err.Error(), "fixture-key") {
			t.Fatalf("HTTP %d: %v", tc.status, err)
		}
	}
}

func TestSavedGooglePlanTurn(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", dir)
	private := make([]byte, 32)
	private[31] = 1
	record := fmt.Sprintf(`{"schema_version":1,"active_account_sub":"123","accounts":{"123":{"subject":"123","email":"test@example.test","client_id":"gx-test","access_token":"plan-access","access_token_expires_at_s":%d,"refresh_token":"refresh","refresh_token_expires_at_s":%d,"dpop_private_key":"%s","granted_scopes":[]}}}`, time.Now().Unix()+3600, time.Now().Unix()+7200, base64.RawURLEncoding.EncodeToString(private))
	if err := gateway.WritePrivateFile(filepath.Join(dir, googleauth.SessionFile), []byte(record)); err != nil {
		t.Fatal(err)
	}
	hits := 0
	c := Client{Protocol: "google", Model: GoogleDefaultModel, APIKey: "also-configured", HTTP: &http.Client{Transport: googleTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		expected := "Bearer plan-access"
		if hits == 2 {
			expected = "Bearer replaced-access"
		}
		if r.URL.String() != "https://generativelanguage.googleapis.com/v1beta/interactions:createPerUserQuota" || r.Header.Get("Authorization") != expected || r.Header.Get("x-goog-api-key") != "" || r.Header.Get("DPoP") != "" {
			t.Fatal("incorrect Google plan request")
		}
		if hits == 1 {
			// A second gx process has already replaced the token rejected here.
			rotated := strings.Replace(record, "plan-access", "replaced-access", 1)
			if err := gateway.WritePrivateFile(filepath.Join(dir, googleauth.SessionFile), []byte(rotated)); err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}
		f, err := os.Open("testdata/google-text.sse")
		return &http.Response{StatusCode: 200, Body: f}, err
	})}}
	if status := c.LocalAuth(); status.Source != "Google AI Ultra plan" {
		t.Fatal(status.Source)
	}
	if rows, public, err := c.ListGoogleModels(context.Background()); public || err != nil || len(rows) != len(geminiLineup) || hits != 0 {
		t.Fatal("plan model list used the wrong credential")
	}
	msg, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil)
	if err != nil || msg.Content == "" || hits != 2 {
		t.Fatal("saved plan turn failed", err)
	}
	if _, err := profile.SetGoogleCredentialSource(dir, profile.GeminiAPIKey); err != nil {
		t.Fatal(err)
	}
	keyHits := 0
	c.HTTP = &http.Client{Transport: googleTransport(func(r *http.Request) (*http.Response, error) {
		keyHits++
		if r.Header.Get("x-goog-api-key") != c.APIKey || r.Header.Get("Authorization") != "" {
			t.Fatal("key preference used a plan credential")
		}
		switch r.URL.Path {
		case "/v1beta/models":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"name":"models/gemini-4-neon","supportedGenerationMethods":["generateContent"]}]}`))}, nil
		case "/v1beta/interactions":
			f, err := os.Open("testdata/google-text.sse")
			return &http.Response{StatusCode: 200, Body: f}, err
		default:
			t.Fatal("incorrect API key route", r.URL.Path)
			return nil, io.EOF
		}
	})}
	if status := c.LocalAuth(); status.Source != "API key" {
		t.Fatal(status)
	}
	if _, err := c.Models(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil); err != nil || keyHits != 2 {
		t.Fatal("key selection failed", keyHits, err)
	}
	c.APIKey = ""
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	if _, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil); err == nil || keyHits != 2 {
		t.Fatal("used the plan after the selected key disappeared", err)
	}
	c.APIKey = "also-configured"
	c.GoogleCredentialSource = profile.GoogleSubscription
	if status := c.LocalAuth(); status.Source != "Google AI Ultra plan" {
		t.Fatal(status)
	}
	if err := os.Remove(filepath.Join(dir, googleauth.SessionFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil); err == nil || keyHits != 2 {
		t.Fatal("used another credential after the plan disappeared", err)
	}

}

func TestGooglePlanHTTPNotices(t *testing.T) {
	for _, tc := range []struct {
		status                        int
		reason, message, kind, notice string
	}{
		{429, "", "Reached today's plan limit", "quota_exhausted", "gx login google --api-key"},
		{401, "", "", "unauthorized", "Sign in with Google again"},
		{403, "ACCESS_TOKEN_SCOPE_INSUFFICIENT", "", "forbidden", "Sign in with Google again"},
		{403, "SERVICE_DISABLED", "", "forbidden", "disabled for this Google project"},
		{403, "", "OAuth client is not authorized", "forbidden", "turned off sign-in for gx"},
		{403, "", "serviceusage.services.use", "forbidden", "still setting up your plan"},
		{402, "", "subscription required https://one.google.com/ai).", "forbidden", "https://one.google.com/ai."},
		{400, "API_KEY_INVALID", "", "forbidden", "Google AI Ultra subscription"},
	} {
		raw, _ := json.Marshal(object{"error": object{"message": tc.message, "details": []object{{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": tc.reason}}}})
		err := googleResponseFailure(&http.Response{StatusCode: tc.status}, raw, "model", "private-token", true)
		var kind interface{ FailureKind() string }
		if !errors.As(err, &kind) || kind.FailureKind() != tc.kind || !strings.Contains(err.Error(), tc.notice) {
			t.Errorf("HTTP %d %s: %v", tc.status, tc.reason, err)
		}
	}
}

func TestDamagedGoogleSessionStatusAndRequest(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", dir)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	if err := gateway.WritePrivateFile(filepath.Join(dir, googleauth.SessionFile), []byte("{broken-fixture-token")); err != nil {
		t.Fatal(err)
	}
	c := Client{Protocol: "google", Model: "gemini-4-neon", HTTP: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("submitted a request with a damaged login")
		return nil, io.EOF
	})}}
	const help = "Your saved Google sign-in is damaged. Run gx login google to sign in again."
	if state := c.LocalAuth(); state.Source != "missing" || state.Help != help {
		t.Fatalf("credential status = %+v", state)
	}
	if _, err := c.Models(context.Background()); err != nil {
		t.Fatalf("offline model list: %v", err)
	}
	if _, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil); err == nil || err.Error() != help {
		t.Fatalf("turn error = %v", err)
	}
}

func TestGoogleCatalogDisplayNames(t *testing.T) {
	for _, tc := range []struct{ id, listed, want string }{
		{"gemini-4-neon", "Other", "Gemini 4 Neon"},
		{"gemini-flash-lite-latest", " Preview ", "Preview"},
		{"gemini-flash-lite-latest", "", "Gemini 3.5 Flash-Lite"},
		{"unknown", " Example ", "Example"},
		{"unknown", "bad\x1b", "unknown"},
		{"unknown", strings.Repeat("x", 129), "unknown"},
	} {
		row := googleCatalogRow(tc.id, listedGoogleModel{DisplayName: tc.listed})
		if row.DisplayName != tc.want || row.ID != tc.id {
			t.Errorf("%q: got %q (%q), want %q", tc.id, row.DisplayName, row.ID, tc.want)
		}
	}
}

func TestGeminiErrorBodyLimits(t *testing.T) {
	nested := func(depth int) string {
		return `{"error":{"message":"API key not valid","extra":` + strings.Repeat("[", depth-2) + "0" + strings.Repeat("]", depth-2) + "}}"
	}
	exact := nested(32)
	exact += strings.Repeat(" ", 8192-len(exact))
	resp := &http.Response{StatusCode: 400}
	for _, tc := range []struct {
		raw        string
		keyRefused bool
	}{
		{exact, true}, {exact + " ", false}, {nested(33), false},
		{`{"error":{"message":"payload_too_large"}}` + strings.Repeat(" ", 8192), false},
		{"payload_too_large", false},
	} {
		err := googleResponseFailure(resp, []byte(tc.raw), "gemini", "", false)
		if strings.Contains(err.Error(), "Paste a valid key") != tc.keyRefused || errors.Is(err, errRequestTooLarge) {
			t.Errorf("len=%d: %v", len(tc.raw), err)
		}
	}
}
