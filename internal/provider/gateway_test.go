package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
	"gx/internal/profile"

	"gx/internal/model"
)

func TestGatewayGenerationIdentity(t *testing.T) {
	const id = "gen_01ARZ3NDEKTSV4RRFFQ69G5FAV"
	for _, tc := range []struct{ first, second, want string }{
		{id, id, id},
		{id, "gen_01ARZ3NDEKTSV4RRFFQ69G5FAX", id},
		{"gen_01ARZ3NDEKTSV4RRFFQ69G5FAI", id, id},
		{"invalid", "", ""},
	} {
		frames := []string{
			`{"type":"response-metadata","id":"resp_1","modelId":false}`,
			`{"type":"response-metadata","modelId":"provider/resolved"}`,
			`{"type":"text-start","id":"t1","providerMetadata":{"gateway":{"generationId":"` + tc.first + `"}}}`,
			`{"type":"response-metadata","modelId":"provider/other"}`,
			`{"type":"finish","finishReason":{"unified":"stop"},"providerMetadata":{"gateway":{"generationId":"` + tc.second + `"}}}`,
		}
		reply, err := readGatewayReply(strings.NewReader("data: "+strings.Join(frames, "\n\ndata: ")+"\n\n"), nil, "alias")
		if err != nil || reply.GenerationID != tc.want || reply.ServedModel != "provider/resolved" {
			t.Fatalf("first=%q second=%q: generation=%q model=%q err=%v", tc.first, tc.second, reply.GenerationID, reply.ServedModel, err)
		}
	}
}

func TestGatewayStreamToolArguments(t *testing.T) {
	for _, ended := range []bool{true, false} {
		frames := []string{`{"type":"tool-input-start","id":"one","toolName":"read_file"}`, `{"type":"tool-input-delta","id":"one","delta":"{\"path\":\"fixture\"}"}`}
		if ended {
			frames = append(frames, `{"type":"tool-input-end","id":"one"}`)
		}
		frames = append(frames, `{"type":"tool-call","toolCallId":"one"}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`)
		msg, err := readGatewayReply(strings.NewReader("data: "+strings.Join(frames, "\n\ndata: ")+"\n\n"), nil, "m")
		if err != nil || len(msg.Calls) != 1 {
			t.Fatal(msg, err)
		}
		call := msg.Calls[0]
		if ended && (call.Arguments != `{"path":"fixture"}` || call.ArgumentError != "") || !ended && call.ArgumentError == "" {
			t.Fatal(call)
		}
	}
}

type gatewayStreamTransport struct{}

func (gatewayStreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r, w := io.Pipe()
	go func() {
		_, err := io.WriteString(w, "data: "+`{"type":"text-delta","id":"answer","delta":"visible"}`+"\n\n")
		if err == nil {
			<-req.Context().Done()
		}
		w.CloseWithError(req.Context().Err())
	}()
	return &http.Response{StatusCode: 200, Body: r}, nil
}
func TestGatewayCancelAfterVisibleText(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	client := Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: gatewayStreamTransport{}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var received string
	msg, err := client.Turn(ctx, []model.Message{{Role: "user", Content: "test"}}, nil, func(text string) { received += text; cancel() })
	if !errors.Is(err, context.Canceled) || received != "visible" || len(msg.Calls) != 0 {
		t.Fatal(msg, received, err)
	}
}

func TestGatewaySummaryModelsRequireCurrentTeamCoverage(t *testing.T) {
	const primary = "MOONSHOTAI/kimi-k3"
	const alternate = "zai/glm-5.3"
	const standard = "anthropic/claude-sonnet-5"
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "first-team")
	c := Client{Protocol: "gateway", Model: primary}
	setCatalog := func(primaryPaid, alternatePaid bool) {
		c.capabilityCatalog.Store(&capabilityCatalog{connection: c.ConnectionID(), credential: c.catalogCredential(), models: map[string]Capabilities{
			"moonshotai/kimi-k3": {TokenPass: primaryPaid}, "ZAI/GLM-5.3": {TokenPass: alternatePaid},
		}})
	}
	check := func(want string) {
		t.Helper()
		p, f := c.SummaryModels()
		if p != primary || f != want {
			t.Fatalf("models = %q, %q; want %q, %q", p, f, primary, want)
		}
	}
	check(standard)
	setCatalog(true, false)
	check(standard)
	setCatalog(false, true)
	check(standard)
	setCatalog(true, true)
	check(alternate)
	t.Setenv("AI_GATEWAY_API_KEY", "second-team")
	check(standard)
}

type heldPassCredits struct {
	started, release chan struct{}
}

func (f heldPassCredits) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != "/coding-agent/v1/credits" {
		return nil, errors.New("unexpected catalog request")
	}
	close(f.started)
	select {
	case <-f.release:
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"token_pass":null}`))}, nil
}

func TestRememberedGatewayPassStartsWhileCreditsPending(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8319")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "team-fixture")
	for _, save := range []bool{true, false} {
		root := t.TempDir()
		id := gateway.CurrentTeam().ID
		if err := profile.SaveTokenPass(root, id, true); err != nil {
			t.Fatal(err)
		}
		f := heldPassCredits{make(chan struct{}), make(chan struct{})}
		prev := http.DefaultTransport
		http.DefaultTransport = f
		c := Client{Protocol: "gateway"}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		name, paid := c.GatewayStartModel(ctx, root, "", save)
		<-f.started
		pending := ctx.Err() == nil
		close(f.release)
		c.WaitGatewayCheck()
		cancel()
		http.DefaultTransport = prev
		if !pending || name != tokenPassDefaultModel || !paid {
			t.Fatalf("cached selection: %s, paid=%t, pending=%t", name, paid, pending)
		}
		active, known := profile.TokenPass(root, id)
		if !known || active == save || !c.teamHasNoPass() {
			t.Fatalf("save=%t: stored %t, %t, denied=%t", save, active, known, c.teamHasNoPass())
		}
	}
}

func TestGatewayCreditCodes(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"error":{"code":"credit_card_required"}}`, true},
		{`{"error":{"type":"insufficient_quota"}}`, true},
		{`{"error":{"code":"invalid_api_key","type":"insufficient_quota"}}`, false},
		{`{"error":{"message":"credit_card_required"}}`, false},
		{`{"error":{"code":"rate_limit_exceeded"}}`, false},
		{`credit_card_required`, false},
	} {
		if got := namesOutOfCredits([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: got %v", tc.body, got)
		}
	}
}

func TestGatewayForbiddenMasksAndBoundsDetail(t *testing.T) {
	raw := []byte(`{"error":{"param":{"name":"AccessError","message":"secret-value AI_GATEWAY_API_KEY=example-private-key Authorization: Bearer another-secret\u001b[31m"}}}`)
	detail, noPass := gateway.HTTPDiagnostic(403, raw, "secret-value")
	if noPass || !strings.Contains(detail, "AccessError") || strings.Contains(detail, "secret-value") || strings.Contains(detail, "example-private-key") || strings.Contains(detail, "another-secret") || strings.ContainsRune(detail, 27) {
		t.Fatal(detail, noPass)
	}
}

func TestGatewayFinishRoutingIgnoresMalformedMetadata(t *testing.T) {
	for _, tc := range []struct{ routing, want string }{
		{`{"finalProvider":"primary","resolvedProvider":"backup"}`, "primary"},
		{`{"resolvedProvider":"backup"}`, "backup"},
		{`{"finalProvider":null,"resolvedProvider":"backup"}`, ""},
		{`{"finalProvider":"bad\u001b[0m"}`, ""},
		{`"unexpected"`, ""},
	} {
		wire := "data: " + `{"type":"finish","finishReason":{"unified":"stop"},"providerMetadata":{"gateway":{"routing":` + tc.routing + `}}}` + "\n\n"
		msg, err := readGatewayReply(strings.NewReader(wire), nil, "fixture")
		if err != nil || msg.ServedBy != tc.want {
			t.Fatal(tc.routing, msg, err)
		}
	}
}

func TestGatewayModelReplyOutlastsPendingCredits(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8319")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "team-fixture")
	for _, save := range []bool{true, false} {
		root := t.TempDir()
		id := gateway.CurrentTeam().ID
		if err := profile.SaveTokenPass(root, id, false); err != nil {
			t.Fatal(err)
		}
		f := heldPassCredits{make(chan struct{}), make(chan struct{})}
		previous := http.DefaultTransport
		http.DefaultTransport = f
		c := Client{Protocol: "gateway", Model: "fixture"}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c.GatewayStartModel(ctx, root, c.Model, save)
		select {
		case <-f.started:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		c.observeGatewayPass(gatewayTeam{c.ConnectionID(), c.catalogCredential()}, true)
		close(f.release)
		c.WaitGatewayCheck()
		cancel()
		http.DefaultTransport = previous
		active, known := profile.TokenPass(root, id)
		if !known || active != save || c.teamHasNoPass() {
			t.Fatalf("save=%t, active=%t, known=%t, denied=%t", save, active, known, c.teamHasNoPass())
		}
	}
}

func TestGatewayUnreadableFinish(t *testing.T) {
	call := `{"type":"tool-call","toolCallId":"discard","toolName":"write_file","input":{"path":"discarded"}}`
	for _, reason := range []string{"null", "true", `"stop"`, `{}`, `{"unified":22}`, `{"unified":"unknown"}`} {
		wire := events(call, `{"type":"finish","finishReason":`+reason+`}`)
		msg, err := readGatewayReply(strings.NewReader(wire), nil, "m")
		if !errors.Is(err, errIncomplete) || len(msg.Calls) != 0 {
			t.Fatal(reason, msg, err)
		}
	}
	wire := events(`{"type":"error","code":"invalid_request_error"}`, `{"type":"finish"}`)
	if _, err := readGatewayReply(strings.NewReader(wire), nil, "m"); !errors.Is(err, model.ErrRequestRejected) {
		t.Fatal(err)
	}
	wire = events(`{"type":"text-delta","delta":"done"}`, `{"type":"finish","finishReason":{"unified":"stop","raw":42}}`)
	if msg, err := readGatewayReply(strings.NewReader(wire), nil, "m"); err != nil || msg.Content != "done" {
		t.Fatal(msg, err)
	}
}

func TestGatewayFinishMatchesToolCalls(t *testing.T) {
	const call = `{"type":"tool-call","toolCallId":"pending","toolName":"read_file","input":{"path":"file"}}`
	for _, tc := range []struct {
		reason      string
		call, valid bool
	}{
		{"other", true, false}, {"other", false, true}, {"tool-calls", false, false},
		{"tool-calls", true, true}, {"stop", true, false}, {"stop", false, true},
	} {
		frames := []string{}
		if tc.call {
			frames = append(frames, call)
		}
		frames = append(frames, `{"type":"finish","finishReason":{"unified":"`+tc.reason+`"}}`)
		msg, err := readGatewayReply(strings.NewReader(events(frames...)), nil, "m")
		if (err == nil) != tc.valid || (len(msg.Calls) > 0) != (tc.valid && tc.call) {
			t.Fatal(tc, msg, err)
		}
	}
}

func TestGatewayRejectedStream(t *testing.T) {
	for _, kind := range []string{"invalid_request_error", "invalid_prompt"} {
		wire := "data: " + `{"type":"error","providerError":{"code":"` + kind + `"}}` + "\n\n"
		_, err := readGatewayReply(strings.NewReader(wire), nil, "m")
		if !errors.Is(err, model.ErrRequestRejected) {
			t.Fatalf("%s: got %v", kind, err)
		}
	}
}

func TestGatewayStreamFailureDetail(t *testing.T) {
	const key = "gateway-fixture-credential"
	for _, tc := range []struct{ event, want string }{
		{`{"type":"error","code":"invalid_prompt","message":"messages.1.content is missing"}`, "invalid_prompt: messages.1.content is missing"},
		{`{"type":"error","error":{"type":"error","message":"wrapper","error":{"type":"invalid_request_error","message":"bad gateway-fixture-credential\u001b[0m"}}}`, `invalid_request_error: bad [redacted]\x1b[0m`},
		{`{"type":"error","providerError":{"code":"permission_error","detail":"account disabled"}}`, "provider_error: account disabled"},
		{`{"type":"error","statusCode":403,"message":"Access denied"}`, "provider_error: Access denied"},
		{`{"type":"error","error":{"type":"AI_APICallError","message":"Required field is missing","param":{"statusCode":400}}}`, "AI_APICallError: Required field is missing"},
	} {
		err := gatewayErrorEvent(tc.event, key).err
		if err.Error() != tc.want {
			t.Fatalf("got %q, want %q", err, tc.want)
		}
	}
	detail := gatewayErrorEvent(`{"type":"error","code":"invalid_request_error","message":"password=hide `+strings.Repeat("x", 700)+`"}`, key).err.Error()
	if len(detail) > 256 || !strings.Contains(detail, "password=[redacted]") || !strings.HasSuffix(detail, "...") {
		t.Fatal(detail)
	}
	const rejected = `{"type":"error","providerError":{"type":"invalid_request_error","message":"bad input"}}`
	for _, end := range []string{"[DONE]", `{"type":"finish","finishReason":{"unified":"error"}}`} {
		wire := events(`{"type":"error","code":"server_error","message":"earlier"}`, rejected, `{"type":"error","code":"rate_limit_error","message":"later"}`, end)
		_, err := readGatewayReply(strings.NewReader(wire), nil, "m")
		if !errors.Is(err, model.ErrRequestRejected) || err.Error() != "invalid_request_error: bad input" {
			t.Fatal(err)
		}
		var stream *GatewayStreamFailure
		if !errors.As(err, &stream) || stream.ErrorFinish != (end != "[DONE]") {
			t.Fatalf("wrong terminal stream classification for %s: %+v", end, stream)
		}
	}
}

func TestGatewayStreamErrorPrecedence(t *testing.T) {
	const transient = `{"type":"error","error":{"type":"error","error":{"type":"overloaded_error"}}}`
	const timeout = `{"type":"finish","finishReason":{"unified":"error","raw":"gateway_stream_timeout"}}`
	const limited = `{"type":"error","providerError":{"code":"rate_limit_error"}}`
	const denied = `{"type":"error","code":"invalid_request_error","statusCode":503}`
	const stop = `{"type":"finish","finishReason":{"unified":"stop"}}`
	for _, tc := range []struct {
		events  []string
		cause   string
		success bool
	}{
		{[]string{transient}, "server", false},
		{[]string{transient, timeout}, "dropped", false},
		{[]string{transient, limited, timeout}, "rate_limited", false},
		{[]string{denied, limited, timeout}, "", false},
		{[]string{limited, denied, "[DONE]"}, "rate_limited", false},
		{[]string{limited, stop}, "", true},
		{[]string{`{"type":"error","error":{"code":"insufficient_quota","statusCode":429}}`}, "", false},
		{[]string{`{"type":"error","error":{"param":{"statusCode":503},"type":"AI_APICallError"}}`}, "server", false},
		{[]string{`{"type":"error","error":{"code":"unknown","statusCode":"503"}}`}, "", false},
		{[]string{`{"type":"error","error":"arbitrary provider message"}`, `{"type":"finish","finishReason":{"unified":"error"}}`}, "server", false},
		{[]string{`{"type":"finish","code":"gateway_stream_timeout","finishReason":{"unified":"stop"}}`}, "dropped", false},
	} {
		wire := "data: " + strings.Join(tc.events, "\n\ndata: ") + "\n\n"
		_, err := readGatewayReply(strings.NewReader(wire), nil, "m")
		var retry *model.RetryFailure
		if (err == nil) != tc.success || errors.As(err, &retry) != (tc.cause != "") || retry != nil && retry.Cause != tc.cause {
			t.Errorf("%s: got %v, want retry cause %q, success %t", wire, err, tc.cause, tc.success)
		}
	}
}

func TestGatewayFilterBlockRequiresMatchingCodeMessageAndStatus(t *testing.T) {
	const message = "Output blocked by content filtering policy"
	for _, tc := range []struct {
		raw     string
		blocked bool
	}{
		{`{"error":{"error":{"type":"invalid_request_error","message":"` + message + `"}}}`, true},
		{`{"providerError":{"code":"invalid_request_error","statusCode":400,"message":"` + message + `"}}`, true},
		{`{"statusCode":"400","error":{"code":"invalid_request_error","message":"` + message + `"}}`, false},
		{`{"providerError":{"param":{"statusCode":403},"code":"invalid_request_error","message":"` + message + `"}}`, false},
		{`{"error":{"message":"` + message + `","error":{"type":"invalid_request_error"}}}`, false},
	} {
		var retry *model.RetryFailure
		err := gatewayErrorEvent(tc.raw, "").err
		if (errors.As(err, &retry) && retry.Cause == "content_filter") != tc.blocked {
			t.Fatal(tc.raw, err)
		}
	}
}

func TestGatewayStreamTokenProgress(t *testing.T) {
	var updates [][2]uint64
	ctx := model.WithStreamProgress(context.Background(), func(reasoning, arguments uint64) {
		updates = append(updates, [2]uint64{reasoning, arguments})
	})
	frames := []string{
		`{"type":"reasoning-delta","id":"r","delta":"private reasoning"}`,
		`{"type":"tool-input-start","id":"one","toolName":"read_file"}`,
		`{"type":"tool-input-delta","id":"one","delta":"{\"path\":\""}`,
		`{"type":"tool-input-delta","id":"one","delta":"README.md\"}"}`,
		`{"type":"tool-input-end","id":"one"}`,
		`{"type":"tool-call","toolName":"read_file","toolCallId":"one","input":{"path":"README.md"}}`,
		`{"type":"finish","finishReason":{"unified":"tool-calls"}}`,
	}
	var visible strings.Builder
	m, err := readGatewaySearchReply(ctx, strings.NewReader("data: "+strings.Join(frames, "\n\ndata: ")+"\n\n"), func(text string) { visible.WriteString(text) }, "m", "", "")
	var reasoning, arguments model.TokenEstimator
	reasoning.Add("private reasoning")
	arguments.Add(`{"path":"README.md"}`)
	if err != nil || len(m.Calls) != 1 || visible.Len() != 0 || len(updates) != 3 || updates[0][0] != reasoning.Count() || updates[0][1] != 0 || updates[1][1] == 0 || updates[2][1] <= updates[1][1] || updates[2][1] != arguments.Count() {
		t.Fatalf("updates=%v visible=%q reply=%v err=%v", updates, visible.String(), m, err)
	}
}

func TestEditorGatewayCreditsAndSessionObservations(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8319")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "team-fixture")
	for _, observed := range []bool{false, true} {
		root := t.TempDir()
		held := heldPassCredits{make(chan struct{}), make(chan struct{})}
		prev := http.DefaultTransport
		http.DefaultTransport = held
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		var check GatewayStartup
		check.Begin(ctx, &Client{Protocol: "gateway"}, root, true)
		<-held.started
		sessionClient := &Client{Protocol: "gateway", Model: "primary"}
		check.Attach(sessionClient)
		prompt, interrupt := context.WithCancel(ctx)
		interrupt()
		before := time.Now()
		check.EditorModel(prompt, sessionClient, nil)
		if time.Since(before) > time.Second {
			t.Error("interrupted prompt waited for the startup deadline")
		}
		select {
		case <-check.done:
			t.Error("interrupting a prompt ended the shared lookup")
		default:
		}
		team := gatewayTeam{sessionClient.ConnectionID(), sessionClient.catalogCredential()}
		sessionClient.capabilityCatalog.Store(&capabilityCatalog{connection: team.connection, credential: team.credential, models: map[string]Capabilities{
			"primary": {TokenPass: true}, "zai/glm-5.3-flash": {TokenPass: true},
		}})
		if observed {
			sessionClient.observeGatewayPass(team, true)
		}
		close(held.release)
		check.Wait()
		cancel()
		http.DefaultTransport = prev
		if sessionClient.teamHasNoPass() == observed {
			t.Fatalf("observed=%t, stale session coverage", observed)
		}
		if got := sessionClient.TitleConnection().TitleModel(); (got == "zai/glm-5.3-flash") != observed {
			t.Fatalf("observed=%t, title model %s", observed, got)
		}
		active, known := profile.TokenPass(root, gateway.CurrentTeam().ID)
		if !known || active != observed {
			t.Fatalf("stored coverage %v known %v, want %v", active, known, observed)
		}
		later := &Client{Protocol: "gateway"}
		check.Attach(later)
		if _, paid := check.EditorModel(context.Background(), later, nil); paid != observed {
			t.Fatalf("later session coverage %t", paid)
		}
		later.observeGatewayPass(team, !observed)
		if sessionClient.teamHasNoPass() != observed {
			t.Fatal("session missed a model reply after credits settled")
		}
	}
}

func TestGatewaySavedSearchPreviewLastsUntilFinish(t *testing.T) {
	var previews []string
	ctx := model.WithToolPreview(context.Background(), func(name, prefix string) bool {
		previews = append(previews, name)
		return name != ""
	})
	var frames []string
	for _, id := range []string{"one", "two"} {
		frames = append(frames,
			`{"type":"tool-input-start","id":"`+id+`","toolName":"read_tool_result"}`,
			`{"type":"tool-input-delta","id":"`+id+`","delta":"{\"handle\":\"test\",\"query\":\"`+id+`\"}"}`,
			`{"type":"tool-input-end","id":"`+id+`"}`,
			`{"type":"tool-call","toolCallId":"`+id+`"}`)
	}
	frames = append(frames, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`)
	_, err := readGatewaySearchReply(ctx, strings.NewReader("data: "+strings.Join(frames, "\n\ndata: ")+"\n\n"), nil, "m", "", "")
	if err != nil || strings.Join(previews, ",") != "read_tool_result,read_tool_result," {
		t.Fatal(previews, err)
	}
}

const fallbackSizeBody = `{"error":{"message":"Bad Request"},"providerMetadata":{"gateway":{"routing":{"modelAttempts":[{"providerAttempts":[{"statusCode":413},{"statusCode":400}]}]}}}}`

func TestGatewayFallbackSizeRecovery(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	c := Client{Protocol: "gateway", Model: "fixture"}
	native := true
	c.capabilityCatalog.Store(&capabilityCatalog{connection: c.ConnectionID(), credential: c.catalogCredential(), models: map[string]Capabilities{"fixture": {ImageInput: &native}}})
	first, last := pngFrame(1, 1, 'A'), pngFrame(1, 1, 'B')
	history := []model.Message{{Role: "user", Content: "Describe these", Images: []model.Image{{ID: 1, MediaType: "image/png", Base64: first}, {ID: 2, MediaType: "image/png", Base64: last}}}}
	calls := 0
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls++
		if !strings.Contains(string(body), last) || strings.Contains(string(body), first) != (calls == 1) {
			t.Errorf("unexpected image selection on request %d", calls)
		}
		if calls == 1 {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, fallbackSizeBody)
			return
		}
		io.WriteString(w, events(`{"type":"text-delta","delta":"done"}`, `{"type":"finish","finishReason":{"unified":"stop"}}`))
	}))
	msg, err := c.Turn(context.Background(), history, nil, nil)
	if err != nil || msg.Content != "done" || calls != 2 || len(history[0].Images) != 2 {
		t.Fatalf("calls=%d text=%q err=%v", calls, msg.Content, err)
	}
}

func TestGatewayFallbackSizeMetadata(t *testing.T) {
	for _, body := range []string{
		"Bad Request", fallbackSizeBody + "!", fallbackSizeBody + strings.Repeat(" ", 64<<10),
		strings.Replace(fallbackSizeBody, "413", "400", 1),
		strings.Replace(fallbackSizeBody, "413", `"413"`, 1),
		strings.Replace(fallbackSizeBody, "413", "413.0", 1),
		strings.Replace(fallbackSizeBody, "providerAttempts", "unrelated", 1),
		`{"providerMetadata":[]}`,
	} {
		if gatewayRejectedSize([]byte(body)) {
			t.Errorf("unexpected size rejection for %.160s", body)
		}
	}
	mixed := strings.Replace(fallbackSizeBody, `"modelAttempts":[`, `"modelAttempts":[null,{"providerAttempts":[false,{}]},`, 1)
	if !gatewayRejectedSize([]byte(mixed)) {
		t.Fatal("missed later model attempt")
	}
}

func TestGatewayDenialRecoveryDiagnostic(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "example.secret")
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{403, `{"error":{"type":"no_providers_available","message":"This API key is scoped to Vercel Token Pass. Providers considered: wafer."}}`, "Choose a Token Pass model"},
		{401, `{"error":{"code":"api_key_required","message":"Invalid example.secret"}}`, "api_key_required: Invalid [redacted]"},
		{402, `{"error":{"code":"quota_for_entity_exceeded","message":"Budget exceeded"}}`, "quota_for_entity_exceeded: Budget exceeded"},
	} {
		c := Client{Protocol: "gateway", Model: "fixture"}
		c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		}))
		_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "test"}}, nil, nil)
		var status interface{ HTTPStatus() int }
		if !errors.As(err, &status) || status.HTTPStatus() != tc.status || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "example.secret") {
			t.Fatalf("%d: %v", tc.status, err)
		}
		if tc.status == 403 {
			var notice interface{ RecoveryNotice() string }
			if !errors.As(err, &notice) || !strings.Contains(notice.RecoveryNotice(), tc.want) || !strings.Contains(notice.RecoveryNotice(), "Provider: wafer") {
				t.Fatal(err)
			}
		}
	}
}

func TestRefusedRotatedGatewayLogin(t *testing.T) {
	const issuer = "http://127.0.0.1:8765"
	t.Setenv("GX_GATEWAY_BASE_URL", issuer)
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", issuer)
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	for _, tc := range []struct{ slug, want string }{
		{"dev-team", "dev-team"}, {"", "team_123"}, {"bad\x1b[2J", "team_123"}, {strings.Repeat("a", 129), "team_123"},
	} {
		home := t.TempDir()
		t.Setenv("GX_HOME", home)
		save := func(token, slug string) error {
			raw, err := json.Marshal(map[string]any{"issuer": issuer, "login_id": strings.Repeat("a", 32), "client_id": "fixture", "team_id": "team_123", "team_slug": slug, "access_token": token, "expires_at": time.Now().Add(time.Hour).Unix()})
			if err != nil {
				return err
			}
			return gateway.WritePrivateFile(filepath.Join(home, gateway.LoginFile), raw)
		}
		if err := save("original-token", "old-label"); err != nil {
			t.Fatal(err)
		}
		c := Client{Protocol: "gateway", Model: "fixture"}
		count := 0
		c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				io.WriteString(w, `{"data":[{"id":"fixture"}]}`)
				return
			}
			count++
			token := "rotated-token"
			if count == 1 {
				token = "original-token"
				if err := save("rotated-token", tc.slug); err != nil {
					t.Error(err)
				}
			}
			if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("x-vercel-ai-gateway-team") != "team_123" {
				t.Error("wrong credential or team on attempt", count)
			}
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"Access denied for rotated-token"}}`)
		}))
		_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hi"}}, nil, nil)
		var retry *model.RetryFailure
		if count != 2 || !errors.As(err, &retry) || retry.Cause != "login_refused" {
			t.Fatalf("calls=%d err=%v", count, err)
		}
		if !strings.Contains(retry.Notice, "Vercel team "+tc.want+".") || !strings.Contains(retry.Notice, "run /login") || !strings.Contains(retry.Notice, "Access denied for [redacted]") || strings.ContainsAny(retry.Notice, "\x1b") || strings.Contains(err.Error(), "rotated-token") {
			t.Fatal(retry.Notice)
		}
	}
}

func TestGatewayFinishUltrafast(t *testing.T) {
	const alias = `"provider_metadata":{"gateway":{"serviceTier":"ultrafast"}}`
	for _, tc := range []struct {
		fields string
		served bool
	}{
		{alias, true},
		{`"providerMetadata":{"gateway":{"serviceTier":"ultrafast"}}`, true},
		{`"providerMetadata":null,` + alias, false},
		{`"providerMetadata":{"gateway":{"serviceTier":"priority"}},` + alias, false},
		{`"providerMetadata":{"gateway":{"ServiceTier":"ultrafast"}}`, false},
		{`"providerMetadata":{"openai":{"serviceTier":"ultrafast"}}`, false},
	} {
		wire := "data: " + `{"type":"finish","finishReason":{"unified":"stop"},` + tc.fields + "}\n\n"
		msg, err := readGatewayReply(strings.NewReader(wire), nil, "fixture")
		if err != nil || msg.UltrafastServed != tc.served {
			t.Fatal(tc.fields, msg.UltrafastServed, err)
		}
	}
}
