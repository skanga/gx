package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/attachment"
	"gx/internal/model"
	"gx/internal/profile"
)

func TestVisionBatchLimits(t *testing.T) {
	var sizes []int
	c := Client{Model: "main", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", VisionModel: "eyes"}}
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sizes = append(sizes, strings.Count(string(raw), "data:image/png;base64,"))
		io.WriteString(w, events(`{"choices":[{"delta":{"content":"12345678"},"finish_reason":"stop"}]}`, "[DONE]"))
	}))
	data := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n"))
	var images []model.Image
	for i := 1; i <= 10; i++ {
		images = append(images, model.Image{ID: i, Base64: data, MediaType: "image/png"})
	}
	images[9].MediaType = "image/jpeg"
	result, err := c.InspectImages(context.Background(), "focus", images, 7)
	if err != nil || result.Success || result.ProviderUnavailable || result.FailureDetail != "some images were unavailable and the remaining Vision requests failed" || len(sizes) != 2 || sizes[0] != 8 || sizes[1] != 1 {
		t.Fatal(sizes, result.Success, err)
	}
	var records struct {
		Images []struct {
			ID    int `json:"image_id"`
			Error struct{ Code string }
		}
	}
	if json.Unmarshal([]byte(result.Content), &records) != nil || len(records.Images) != 10 {
		t.Fatal(result.Content)
	}
	for i, r := range records.Images {
		want := "output_limit_exceeded"
		if i == 9 {
			want = "image_unavailable"
		}
		if r.ID != i+1 || r.Error.Code != want {
			t.Fatal(r)
		}
	}
}

func TestVisionOutputCaptureAcrossConnections(t *testing.T) {
	const document = `{"records":[]}`
	for _, protocol := range []string{"openai-chat-completions", "openai-responses", "anthropic-messages"} {
		t.Run(protocol, func(t *testing.T) {
			c := Client{Connection: &profile.ModProvider{Protocol: protocol, BaseURL: "http://localhost/v1", VisionModel: "eyes"}}
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var wire string
				switch protocol {
				case "anthropic-messages":
					wire = structuredWire("fx_vision_evidence", "tool_use")
				case "openai-responses":
					wire = events(
						`{"type":"response.output_text.delta","item_id":"m","delta":"{\"records\""}`,
						`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","id":"m","content":[{"type":"output_text","text":"{\"records\":[]}" }]}]}}`)
				default:
					wire = events(`{"choices":[{"delta":{"content":"{\"records\""}}]}`, `{"choices":[{"delta":{"content":":[]}"}, "finish_reason":"stop"}]}`, "[DONE]")
				}
				io.WriteString(w, wire)
			}))
			requests := 0
			ctx := model.WithVisionRequestObserver(context.Background(), func(ctx context.Context, _ string, _ []model.Message) (context.Context, func(model.Message, error)) {
				requests++
				return ctx, func(reply model.Message, err error) {
					if err != nil || reply.Content != document[:5] {
						t.Errorf("captured %q, error %v", reply.Content, err)
					}
				}
			})
			result, err := c.InspectImages(ctx, "focus", []model.Image{{ID: 1, MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}, 4)
			if err != nil || requests != 1 || !strings.Contains(result.Content, "Vision produced 14 bytes; the configured budget is 4 bytes.") {
				t.Fatalf("requests=%d result=%+v error=%v", requests, result, err)
			}
		})
	}
}

func TestGatewayVisionCaptureCountsUTF8Bytes(t *testing.T) {
	capture := visionCapture{capacity: 4}
	ctx := context.WithValue(context.Background(), visionCaptureKey{}, &capture)
	wire := events(`{"type":"text-delta","id":"a","delta":"abc二"}`, `{"type":"text-delta","id":"a","delta":"xyz"}`, `{"type":"finish","finishReason":{"unified":"stop"}}`)
	reply, err := readGatewaySearchReply(ctx, strings.NewReader(wire), nil, "eyes", "", "")
	const output = "abc二xyz"
	if err != nil || capture.observed != len(output) || reply.Content != output[:4] {
		t.Fatalf("retained %q observed %d error %v", reply.Content, capture.observed, err)
	}
}

func TestVisionRejectsOversizedSnapshotBeforeRequest(t *testing.T) {
	data := make([]byte, attachment.MaxImageBytes+1)
	copy(data, "\x89PNG\r\n\x1a\n")
	im := model.Image{ID: 1, MediaType: "image/png", Base64: base64.StdEncoding.EncodeToString(data)}
	c := Client{Connection: &profile.ModProvider{VisionModel: "eyes"}}
	ctx := model.WithVisionRequestObserver(context.Background(), func(ctx context.Context, _ string, _ []model.Message) (context.Context, func(model.Message, error)) {
		t.Fatal("oversized image reached the provider request")
		return ctx, nil
	})
	result, err := c.InspectImages(ctx, "focus", []model.Image{im}, 2048)
	if err != nil || result.ProviderUnavailable || result.Success || !strings.Contains(result.Content, `"code":"image_unavailable"`) {
		t.Fatal(result, err)
	}
}

func TestFallbackCapabilityForDeclaredModels(t *testing.T) {
	native := true
	c := Client{Connection: &profile.ModProvider{VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text"}, {ID: "eyes", Vision: &native}}}}
	for _, id := range []string{"text", "eyes", "unknown"} {
		c.Model = id
		_, fallback := c.VisionRoute(context.Background())
		caps, err := c.modelCapabilities(context.Background(), id)
		if err != nil || fallback != (id == "text") || (caps.ImageInput == nil) != (id == "unknown") || caps.ImageInput != nil && *caps.ImageInput != (id == "eyes") {
			t.Fatal(id, caps, fallback, err)
		}
	}
}

func TestTextOnlyVisionReferences(t *testing.T) {
	native := false
	c := Client{Connection: &profile.ModProvider{VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text", Vision: &native}}}}
	history := []model.Message{
		{Role: "user", Content: "look", Images: []model.Image{{ID: 7}, {ID: 2}, {ID: 7}}},
		{Role: "tool", Content: "tool output", Images: []model.Image{{ID: 4}}},
	}
	got := c.projectVisionReferences("text", history)
	if got[0].Content != "look\n\n<available_images>\n[Image #2]\n[Image #7]\n</available_images>" || got[1].Content != "tool output" || len(got[0].Images) != 0 || len(got[1].Images) != 1 {
		t.Fatal(got)
	}
	if history[0].Content != "look" || len(history[0].Images) != 3 || len(history[1].Images) != 1 {
		t.Fatal("projection mutated source messages")
	}
}

func TestToolImageRoutesKeepHistoryAndBoundNotices(t *testing.T) {
	native, textOnly := true, false
	image := model.Image{MediaType: "image/png", Base64: "saved"}
	history := []model.Message{
		{Role: "tool", Content: "capture", Images: []model.Image{image, image}},
		{Role: "tool", Content: "saved capture", ToolImageHandle: "retained"},
		{Role: "tool", Content: "plain"},
	}
	for _, tc := range []struct {
		supported *bool
		fallback  bool
		want      string
	}{{&textOnly, true, "Call vision with the image file's local path"}, {&textOnly, false, "no vision fallback"}, {nil, true, "could not confirm image input support"}} {
		out := projectToolImageRoute(history, tc.supported, tc.fallback)
		for i := range 2 {
			if len(out[i].Images) != 0 || strings.Count(out[i].Content, tc.want) != 1 || !strings.HasSuffix(out[i].Content, history[i].Content) {
				t.Fatalf("tool result %d: %+v", i, out[i])
			}
		}
		if out[1].ToolImageHandle != "retained" || out[2].Content != "plain" {
			t.Fatal(out)
		}
	}
	prefix := projectToolImageRoute(history, &textOnly, true)[0].Content
	history[0].ToolTextLimit = uint64(len(prefix) - len("capture") + 2)
	history[0].Content = "a界b"
	if got := projectToolImageRoute(history, &textOnly, true)[0].Content; got != strings.TrimSuffix(prefix, "capture")+"a" {
		t.Fatal(got)
	}
	out := projectToolImageRoute(history, &native, false)
	if &out[0] != &history[0] || len(out[0].Images) != 2 || out[1].Content != "saved capture" {
		t.Fatal("native replay lost its original tool images or content")
	}
}

func TestTurnRoutesToolImageThroughConfiguredVision(t *testing.T) {
	textOnly := false
	c := Client{Model: "main", Connection: &profile.ModProvider{
		Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1",
		VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "main", Vision: &textOnly}},
	}}
	var request struct {
		Messages []struct{ Role, Content string }
	}
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		io.WriteString(w, events(`{"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`, "[DONE]"))
	}))
	history := []model.Message{
		{Role: "user", Content: "Inspect the screenshot."},
		{Role: "assistant", Calls: []model.Call{{ID: "capture", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "capture", Content: "screen.png", Images: []model.Image{{MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}},
	}
	if _, err := c.Turn(context.Background(), history, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 3 || request.Messages[2].Role != "tool" || !strings.Contains(request.Messages[2].Content, "Call vision with the image file's local path") || !strings.HasSuffix(request.Messages[2].Content, "screen.png") {
		t.Fatal(request)
	}
}

func TestImageGateDistinguishesNewAttachmentsFromEarlierTurns(t *testing.T) {
	no := false
	for _, tc := range []struct {
		model  string
		reason string
	}{{"text", "no vision fallback"}, {"absent", "verify image support"}} {
		t.Run(tc.model, func(t *testing.T) {
			c := Client{Model: tc.model, Connection: &profile.ModProvider{
				Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1",
				Models: []profile.ConnectionModel{{ID: "text", Vision: &no}},
			}}
			requests := 0
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				b, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(b), "[Image #42 was not sent with this request") || strings.Contains(string(b), "data:image/") {
					t.Errorf("wrong historical image projection: %s, %v", b, err)
				}
				io.WriteString(w, events(chatStop, "[DONE]"))
			}))
			history := []model.Message{
				{Role: "user", Content: "screenshot", OpensPromptTurn: true, Images: []model.Image{{ID: 42, MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}},
				{Role: "user", Content: "additional hook context"},
			}
			if _, err := c.Turn(context.Background(), history, nil, nil); err == nil || !strings.Contains(err.Error(), tc.reason) || requests != 0 {
				t.Fatalf("current attachment made %d requests, error %v", requests, err)
			}
			history = append(history, model.Message{Role: "assistant", Content: "previous turn ended"}, model.Message{Role: "user", OpensPromptTurn: true, Content: "continue"})
			if _, err := c.Turn(context.Background(), history, nil, nil); err != nil || requests != 1 || len(history[0].Images) != 1 {
				t.Fatalf("earlier attachment made %d requests, error %v", requests, err)
			}
		})
	}
}

func TestSteeredVisionReferencesBelongToCurrentPrompt(t *testing.T) {
	c := Client{Connection: &profile.ModProvider{VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text"}}}}
	history := []model.Message{
		{Role: "user", OpensPromptTurn: true, Content: "first", Images: []model.Image{{ID: 4}}},
		{Role: "user", Content: "steer first", Images: []model.Image{{ID: 1}, {ID: 4}}},
		{Role: "assistant", Content: "done"},
		{Role: "user", OpensPromptTurn: true, Content: "second", Images: []model.Image{{ID: 3}}},
		{Role: "user", Content: "steer second", Images: []model.Image{{ID: 2}}},
	}
	out := c.projectVisionReferences("text", history)
	if out[0].Content != "first\n\n<available_images>\n[Image #4]\n</available_images>" ||
		out[3].Content != "second\n\n<available_images>\n[Image #1]\n[Image #2]\n[Image #3]\n</available_images>" {
		t.Fatal(out)
	}
	for i, m := range out {
		if len(m.Images) != 0 || (!m.OpensPromptTurn && m.Content != history[i].Content) {
			t.Fatalf("unexpected projection at %d: %+v", i, m)
		}
	}
}

func TestVisionEvidenceUnicodeAndFences(t *testing.T) {
	images := []model.Image{{ID: 1}}
	record := `{"images":[{"image_id":1,"status":"ok","summary":"SUMMARY","visible_text":[],"details":[]}]}`
	for _, tc := range []struct {
		summary string
		valid   bool
	}{{"雪", true}, {"\u00a0", true}, {`\uD83D\uDE00`, true}, {`\uD800`, false}, {"\xff", false}, {" ", false}} {
		raw := strings.Replace(record, "SUMMARY", tc.summary, 1)
		for _, wire := range []string{raw, "```json\r" + raw + "\r```"} {
			if _, ok := visionRecords(wire, images); ok != tc.valid {
				t.Fatalf("summary %q valid=%t, want %t", tc.summary, ok, tc.valid)
			}
		}
	}
}

func TestVisionRetriesUnexpectedProviderToolCall(t *testing.T) {
	c := Client{Model: "main", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", VisionModel: "eyes"}}
	attempts := 0
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			io.WriteString(w, events(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"unexpected","type":"function","function":{"name":"example","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3}}`, "[DONE]"))
			return
		}
		io.WriteString(w, events(`{"choices":[{"delta":{"content":"{\"images\":[{\"image_id\":2,\"status\":\"ok\",\"summary\":\"red\",\"visible_text\":[],\"details\":[]}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5}}`, "[DONE]"))
	}))
	result, err := c.InspectImages(context.Background(), "color", []model.Image{{ID: 2, MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}, 2048)
	if err != nil || !result.Success || attempts != 2 || result.Usage == nil || result.Usage.Input == nil || *result.Usage.Input != 8 {
		t.Fatalf("attempts=%d result=%+v error=%v", attempts, result, err)
	}
}

func TestNativeImageTurnOmitsFallbackVisionBatch(t *testing.T) {
	native := true
	c := Client{Model: "eyes", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", Models: []profile.ConnectionModel{{ID: "eyes", Vision: &native}}}}
	var body string
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body = string(data)
		io.WriteString(w, events(chatStop, "[DONE]"))
	}))
	rejection := c.UnavailableVisionResult(context.Background())
	if !strings.Contains(rejection, "Continue using the model's native image input without Vision.") {
		t.Fatalf("wrong recovery guidance: %s", rejection)
	}
	history := []model.Message{
		{Role: "user", Content: "inspect", Images: []model.Image{{ID: 1, MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}},
		{Role: "assistant", Content: "checking both", Calls: []model.Call{{ID: "a", Name: "vision", Arguments: "{}"}, {ID: "b", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "b", Content: "file evidence"},
		{Role: "tool", ToolCallID: "a", Content: "obsolete fallback answer"},
		{Role: "user", Content: "continue", OpensPromptTurn: true},
		{Role: "assistant", Calls: []model.Call{{ID: "a", Name: "vision", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "a", Content: rejection},
	}
	if _, err := c.Turn(context.Background(), history, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"data:image/png", "checking both", "read_file", "file evidence", "Vision is unavailable for this request."} {
		if !strings.Contains(body, s) {
			t.Errorf("request missing %q", s)
		}
	}
	if strings.Contains(body, "obsolete fallback answer") || strings.Count(body, `"name":"vision"`) != 1 || len(history[1].Calls) != 2 {
		t.Fatal("incorrect vision call projection", body)
	}
}

func TestNativeVisionKeepsGatewayCallSignatureWithItsSibling(t *testing.T) {
	parts := []json.RawMessage{
		json.RawMessage(`{"type":"gx-local-call","index":0,"providerOptions":{"signature":"old"}}`),
		json.RawMessage(`{"type":"gx-local-call","index":1,"providerOptions":{"signature":"keep"}}`),
	}
	m := model.Message{Role: "assistant", Gateway: &model.GatewayReplay{Parts: parts}, Calls: []model.Call{{ID: "a", Name: "vision", Arguments: "{}"}, {ID: "b", Name: "read_file", Arguments: "{}"}}}
	projected := projectNativeVision([]model.Message{m}, 0)
	encoded, err := json.Marshal(gatewayMessageParts("native", projected[0]))
	if err != nil || !strings.Contains(string(encoded), `"signature":"keep"`) || strings.Contains(string(encoded), `"signature":"old"`) || !strings.Contains(string(encoded), `"toolCallId":"b"`) || len(m.Gateway.Parts) != 2 {
		t.Fatalf("gateway replay: %s, %v", encoded, err)
	}
}

func TestVisionResponsesChecksSnapshotBeyondCapture(t *testing.T) {
	wire := events(
		`{"type":"response.output_text.delta","item_id":"m","delta":"abc-old"}`,
		`{"type":"response.completed","response":{"output":[{"type":"message","id":"m","content":[{"type":"output_text","text":"abc-new"}]}]}}`)
	capture := visionCapture{capacity: 3}
	_, err := readModelStream(strings.NewReader(wire), "codex", "eyes", nil, nil, nil, &capture)
	if err != errInvalid || capture.observed != len("abc-old") {
		t.Fatalf("observed %d bytes, error %v", capture.observed, err)
	}
}

func TestNativeVisionRejectsUnpairedResults(t *testing.T) {
	rejection := model.ToolExecutionFailure("vision", nativeVisionUnavailable, "continue")
	result := func(id string) model.Message { return model.Message{Role: "tool", ToolCallID: id, Content: rejection} }
	call := func(id string) model.Message {
		return model.Message{Role: "assistant", Calls: []model.Call{{Name: "vision", ID: id}}}
	}
	text := func(s string) model.Message { return model.Message{Role: "assistant", Content: s} }
	history := []model.Message{
		{Role: "user", Content: "inspect"},
		result("early"), call("early"), text("first"),
		call("missing"), text("second"),
		call("late"), text("third"), result("late"), result("unknown"),
		call("paired"), result("paired"), result("paired"),
		{Role: "tool", ToolCallID: "paired", Content: "obsolete"},
		{Role: "assistant", Calls: []model.Call{{Name: "read_file", ID: "paired"}}}, result("paired"),
		text("done"),
	}
	got := projectNativeVision(history, 0)
	if len(got) != 9 || got[1].Content != "first" || got[2].Content != "second" || got[3].Content != "third" ||
		len(got[4].Calls) != 1 || got[4].Calls[0].Name != "vision" || got[5].Content != rejection ||
		len(got[6].Calls) != 1 || got[6].Calls[0].Name != "read_file" || got[7].Content != rejection || got[8].Content != "done" {
		t.Fatalf("unexpected projection: %+v", got)
	}
}
