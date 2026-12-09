package sdk_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/sdk"
)

func TestCodexCheckpointReplayAuthority(t *testing.T) {
	var body []byte
	client := provider.Client{Protocol: "codex", Model: "fixture", APIKey: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return response(r, `{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"r1","encrypted_content":"opaque-test-value","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}]}}`), nil
	})}}
	ctx := context.Background()
	first, err := client.Turn(ctx, nil, nil, nil)
	if err != nil || first.Codex == nil {
		t.Fatalf("missing Codex response: %v", err)
	}
	source := session.NewEphemeral(t.TempDir())
	if err := source.Append(model.Message{Role: "user", Content: "remember"}); err != nil {
		t.Fatal(err)
	}
	if err := source.Append(first); err != nil {
		t.Fatal(err)
	}
	b, err := source.EngineCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	target := session.NewEphemeral(t.TempDir())
	if err := target.RestoreEngineCheckpoint(b); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model, endpoint string
		want            bool
	}{{"fixture", "", true}, {"other", "", false}, {"fixture", "https://different.invalid", false}} {
		client.Model, client.BaseURL = tc.model, tc.endpoint
		if _, err := client.Turn(ctx, target.Messages(), nil, nil); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte("opaque-test-value")) != tc.want {
			t.Errorf("wrong replay for model %q endpoint %q", tc.model, tc.endpoint)
		}
	}
}

func TestGatewayHostedCheckpointResume(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	var requests int
	frames := []string{
		`{"type":"reasoning-start","id":"r"}`,
		`{"type":"reasoning-delta","id":"r","delta":"retained"}`,
		`{"type":"reasoning-end","id":"r","providerMetadata":{"vertex":{"thoughtSignature":"reasoning-sig"}}}`,
		`{"type":"tool-call","toolCallId":"lookup","toolName":"exa_search","input":{"query":"fixture"},"providerExecuted":true,"providerMetadata":{"vertex":{"thoughtSignature":"call-sig"}}}`,
		`{"type":"tool-result","toolCallId":"lookup","result":{"content":"stored-provider-evidence"}}`,
		`{"type":"text-delta","id":"answer","delta":"remembered"}`,
		`{"type":"finish","finishReason":{"unified":"stop","raw":"stop"},"usage":{"inputTokens":{"total":2},"outputTokens":{"total":2}}}`,
	}
	client := provider.Client{Protocol: "gateway", Model: "fixture", APIKey: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 2 {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			for _, s := range []string{`"type":"tool-call"`, `"type":"tool-result"`, "reasoning-sig", "call-sig", "stored-provider-evidence", "remembered"} {
				if bytes.Count(body, []byte(s)) != 1 {
					t.Errorf("expected one %s in %s", s, body)
				}
			}
			if bytes.Count(body, []byte(`"toolCallId":"lookup"`)) != 2 {
				t.Error("lost provider call/result identity")
			}
		}
		return response(r, strings.Join(frames, "\n\ndata: ")), nil
	})}}
	ctx := context.Background()
	user := model.Message{Role: "user", Content: "remember this"}
	first, err := client.Turn(ctx, []model.Message{user}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := session.NewEphemeral(t.TempDir())
	for _, m := range []model.Message{user, first} {
		if err := source.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		b, err := source.EngineCheckpoint()
		if err != nil {
			t.Fatal(err)
		}
		source = session.NewEphemeral(t.TempDir())
		if err := source.RestoreEngineCheckpoint(b); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range source.Messages() {
		if len(m.Calls) > 0 {
			t.Fatal("restored provider call as a local tool")
		}
	}
	if _, err := client.Turn(ctx, append(source.Messages(), model.Message{Role: "user", Content: "continue"}), nil, nil); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("got %d provider requests", requests)
	}
}

func TestGatewayMixedCheckpointResume(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	frames := []string{
		`{"type":"tool-call","toolCallId":"lookup","toolName":"exa_search","input":{"query":"fixture"},"providerExecuted":true,"providerMetadata":{"vertex":{"thoughtSignature":"search-sig"}}}`,
		`{"type":"tool-call","toolCallId":"read","toolName":"read_file","input":{"path":"go.mod"},"providerMetadata":{"vertex":{"thoughtSignature":"read-sig"}}}`,
		`{"type":"tool-result","toolCallId":"lookup","result":{"content":"search-evidence"}}`,
		`{"type":"finish","finishReason":{"unified":"tool-calls","raw":"tool-calls"},"usage":{"inputTokens":{"total":2},"outputTokens":{"total":2}}}`,
	}
	var requests int
	client := provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			return response(r, strings.Join(frames, "\n\ndata: ")), nil
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		for _, id := range []string{"lookup", "read"} {
			if bytes.Count(body, []byte(`"toolCallId":"`+id+`"`)) != 2 {
				t.Fatalf("missing call or result for %s: %s", id, body)
			}
		}
		for _, value := range []string{"search-sig", "read-sig", "search-evidence", "module fixture"} {
			if bytes.Count(body, []byte(value)) != 1 {
				t.Fatalf("wrong occurrence count for %s: %s", value, body)
			}
		}
		return response(r, strings.Join([]string{`{"type":"text-delta","delta":"done"}`, `{"type":"finish","finishReason":{"unified":"stop","raw":"stop"}}`}, "\n\ndata: ")), nil
	})}}
	ctx := context.Background()
	user := model.Message{Role: "user", Content: "search and read"}
	m, err := client.Turn(ctx, []model.Message{user}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Calls) != 1 || m.Calls[0].ID != "read" {
		t.Fatalf("unexpected calls: %+v", m.Calls)
	}
	s := session.NewEphemeral(t.TempDir())
	for _, msg := range []model.Message{user, m, {Role: "tool", ToolCallID: "read", Content: "module fixture"}, {Role: "assistant", Content: "finished"}} {
		if err := s.Append(msg); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		b, err := s.EngineCheckpoint()
		if err != nil {
			t.Fatal(err)
		}
		s = session.NewEphemeral(t.TempDir())
		if err := s.RestoreEngineCheckpoint(b); err != nil {
			t.Fatal(err)
		}
	}
	ops := s.Operations()
	if len(ops) != 1 || ops[0].Call.ID != "read" || ops[0].Status != "completed" {
		t.Fatalf("unexpected operations: %+v", ops)
	}
	if _, err := client.Turn(ctx, append(s.Messages(), model.Message{Role: "user", Content: "continue"}), nil, nil); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("unexpected number of requests: %d", requests)
	}
}

// The local fx Zig encoder produced the fixture from a screenshot tool result.
func TestFXCheckpointResumesWithScreenshot(t *testing.T) {
	b, err := os.ReadFile("../internal/session/testdata/engine-v2-tool-image.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	s := session.NewEphemeral(t.TempDir())
	if err := s.RestoreEngineCheckpoint(b); err != nil {
		t.Fatal(err)
	}
	b, err = s.EngineCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	s = session.NewEphemeral(t.TempDir())
	if err := s.RestoreEngineCheckpoint(b); err != nil {
		t.Fatal(err)
	}
	msgs := s.Messages()
	if len(msgs) != 4 || msgs[2].ToolCallID != "shot" || len(msgs[2].Images) != 1 {
		t.Fatalf("missing screenshot: %+v", msgs)
	}
	img := msgs[2].Images[0]
	if img.SourceRef != "screen:1" || img.Width != 1 || img.Height != 1 {
		t.Fatalf("lost screenshot metadata: %+v", img)
	}
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/coding-agent/v1/models" {
			return nil, fmt.Errorf("unexpected catalog request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture","tags":["vision"]}]}`))}, nil
	})
	requests := 0
	client := provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		for _, part := range []string{img.Base64, `"mediaType":"image/png"`, `"type":"tool-result"`} {
			if bytes.Count(body, []byte(part)) != 1 {
				t.Fatal("resumed request lost or duplicated screenshot evidence")
			}
		}
		return response(r, `{"type":"text-delta","delta":"seen"}`+"\n\ndata: "+`{"type":"finish","finishReason":{"unified":"stop","raw":"stop"}}`), nil
	})}}
	_, err = client.Turn(context.Background(), append(msgs, model.Message{Role: "user", Content: "describe the screenshot"}), nil, nil)
	if err != nil || requests != 1 {
		t.Fatalf("resume requests %d, error %v", requests, err)
	}
}

func TestGoEngineOpensFXNamedImages(t *testing.T) {
	b, err := os.ReadFile("../internal/session/testdata/engine-v3-named.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	const pixels = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jfaUAAAAASUVORK5CYII="
	raw, err := base64.StdEncoding.DecodeString(pixels)
	if err != nil {
		t.Fatal(err)
	}
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", Checkpoint: b}
	for _, read := range []func(string) ([]byte, error){nil, func(string) ([]byte, error) { return []byte("bad"), nil }, func(string) ([]byte, error) { return make([]byte, len(raw)), nil }} {
		opts.ReadCheckpointImage = read
		e, err := sdk.Open(opts)
		if err == nil {
			e.Close()
			t.Fatal("accepted missing or corrupt host image")
		}
	}
	reads := 0
	opts.ReadCheckpointImage = func(digest string) ([]byte, error) {
		reads++
		if digest != fmt.Sprintf("%x", sha256.Sum256(raw)) {
			t.Fatalf("unexpected image name %s", digest)
		}
		return raw, nil
	}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	portable, err := e.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("expected a shared image to be read once, got %d", reads)
	}
	s := session.NewEphemeral(t.TempDir())
	if err := s.RestoreEngineCheckpoint(portable); err != nil {
		t.Fatal(err)
	}
	msgs := s.Messages()
	if len(msgs) != 4 || len(msgs[0].Images) != 1 || msgs[0].Images[0].Base64 != pixels || len(msgs[2].Images) != 1 || msgs[2].Images[0].Base64 != pixels || msgs[2].Images[0].SourceRef != "screen:1" {
		t.Fatal("lost prompt or tool image after export")
	}
}

// fx encoded both dropped records with their original digest. They are still
// part of the transcript, even if the host happens to retain the same image.
func TestFXDroppedImageCheckpoint(t *testing.T) {
	data, err := os.ReadFile("../internal/session/testdata/engine-v3-dropped.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	s := session.NewEphemeral(t.TempDir())
	for range 2 {
		s = session.NewEphemeral(t.TempDir())
		err = s.RestoreEngineCheckpointWithImages(data, func(string) ([]byte, error) { t.Fatal("requested a dropped image from the host"); return nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		data, err = s.EngineCheckpoint()
		if err != nil {
			t.Fatal(err)
		}
		if data[4] != 3 {
			t.Fatal("lost checkpoint naming version")
		}
	}
	msgs := s.Messages()
	if len(msgs) != 4 || len(msgs[0].Images) != 1 || len(msgs[2].Images) != 1 {
		t.Fatalf("lost dropped records: %+v", msgs)
	}
	digest := msgs[0].Images[0].DroppedDigest
	if len(digest) != 64 || msgs[2].Images[0].DroppedDigest != digest || msgs[2].Images[0].SourceRef != "screen:1" {
		t.Fatal("lost dropped image identity")
	}
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	requests := 0
	client := provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		for _, notice := range []string{"[Image #1 is no longer in this session, which keeps only its newest images.]", "[1 image from this result is no longer in this session, which keeps only its newest images.]"} {
			if bytes.Count(b, []byte(notice)) != 1 {
				t.Fatalf("wrong notice count for %q: %s", notice, b)
			}
		}
		for _, field := range []string{`"type":"file"`, digest, "screen:1"} {
			if bytes.Contains(b, []byte(field)) {
				t.Fatalf("unexpected image field %s", field)
			}
		}
		return response(r, `{"type":"text-delta","delta":"done"}`+"\n\ndata: "+`{"type":"finish","finishReason":{"unified":"stop","raw":"stop"}}`), nil
	})}}
	for _, history := range [][]model.Message{msgs, s.ContextMessages()} {
		if _, err := client.Turn(context.Background(), append(history, model.Message{Role: "user", Content: "continue"}), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if requests != 2 {
		t.Fatalf("sent %d requests", requests)
	}
}

func TestSDKReopensCompactedSession(t *testing.T) {
	data, err := os.ReadFile("../internal/session/testdata/engine-v2-compacted.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture", Checkpoint: data, HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		for _, s := range []string{"Earlier work selected the parser.", "keep this turn", "kept answer", "continue from here"} {
			if bytes.Count(b, []byte(s)) != 1 {
				t.Fatalf("wrong occurrence count for %q in resumed request", s)
			}
		}
		requests++
		return response(r, `{"choices":[{"delta":{"content":"continued"},"finish_reason":"stop"}]}`), nil
	})}}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.SessionID = e.ID()
	opts.Checkpoint = nil
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err = sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	answer, err := e.Prompt(context.Background(), "continue from here")
	if err != nil || answer != "continued" || requests != 1 {
		t.Fatalf("resume: answer %q requests %d error %v", answer, requests, err)
	}
}

func TestSDKResumesFXRuntimeInstructions(t *testing.T) {
	data, err := os.ReadFile("../internal/session/testdata/engine-v4-steering.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture", Checkpoint: data, HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
		}
		var body struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		var ordered []string
		for _, m := range body.Messages {
			ordered = append(ordered, m.Content)
		}
		text := strings.Join(ordered, "\n")
		for _, want := range []string{"initial branch\n\ninitial mode", "first", "checking", "use parser tests", "scoped instructions", "found file", "verify paths", "continue from here", "one", "second", "updated branch", "two", "continue from here"} {
			_, tail, ok := strings.Cut(text, want)
			if !ok {
				t.Fatalf("missing or misplaced %q in resumed request", want)
			}
			text = tail
		}
		seen = true
		return response(r, `{"choices":[{"delta":{"content":"continued"},"finish_reason":"stop"}]}`), nil
	})}}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if _, err = e.Prompt(context.Background(), "continue from here"); err != nil || !seen {
		t.Fatalf("resumed request: seen=%t error=%v", seen, err)
	}
}

func TestSDKTransfersCancelledTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture"}
	opts.HTTPClient = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			return response(r, `{"data":[]}`), nil
		}
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if _, err = e.Prompt(ctx, "inspect parser"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	opts.Checkpoint, err = e.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	opts.StateDir = t.TempDir()
	var seen bool
	opts.HTTPClient = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			return response(r, `{"data":[]}`), nil
		}
		var body struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		var text []string
		for _, m := range body.Messages {
			text = append(text, m.Content)
		}
		tail := strings.Join(text, "\n")
		for _, want := range []string{"inspect parser", "The previous response ended before completion.", "<turn_aborted>", "inspect lexer"} {
			var ok bool
			_, tail, ok = strings.Cut(tail, want)
			if !ok {
				t.Fatalf("missing or misplaced %q", want)
			}
		}
		seen = true
		return response(r, `{"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`), nil
	})}
	other, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = other.Prompt(context.Background(), "inspect lexer"); err != nil || !seen {
		t.Fatalf("fresh session: seen=%t error=%v", seen, err)
	}
}

func TestSDKCheckpointMetadata(t *testing.T) {
	data, err := os.ReadFile("../internal/session/testdata/engine-v2-metadata.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Checkpoint: data, Model: "fixture", APIKey: "fixture"}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := sdk.CheckpointMeta{LibFXVersion: "2", ToolSchemaHash: "schema-A", Model: "fixture-A"}
	if got := e.RestoredCheckpointMeta(); got != want {
		t.Fatalf("restored metadata = %+v", got)
	}
	opts.SessionID = e.ID()
	opts.Checkpoint = nil
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err = sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if got := e.RestoredCheckpointMeta(); got != want {
		t.Fatalf("reopened metadata = %+v", got)
	}
	current := sdk.CheckpointMeta{LibFXVersion: "gx-test", ToolSchemaHash: "schema-B", Model: "fixture-B"}
	data, err = e.CheckpointWithMeta(current)
	if err != nil {
		t.Fatal(err)
	}
	opts.SessionID = ""
	opts.Checkpoint = data
	other, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if got := other.RestoredCheckpointMeta(); got != current {
		t.Fatalf("export metadata = %+v", got)
	}
	current.Model = strings.Repeat("€", 342)
	if _, err = e.CheckpointWithMeta(current); err == nil {
		t.Fatal("accepted model over byte limit")
	}
}
