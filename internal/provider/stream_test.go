package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
)

func readModelStream(body io.Reader, protocol, requestedModel string, emit func(string), report model.StreamProgress, prior *gatewayCallIDs, capture *visionCapture) (model.Message, error) {
	return readModelStreamContext(model.WithStreamProgress(context.Background(), report), body, protocol, requestedModel, emit, prior, capture)
}

func readStream(body io.Reader, codex bool, emit func(string)) (model.Message, error) {
	protocol := "chat"
	if codex {
		protocol = "codex"
	}
	return readModelStream(body, protocol, "", emit, nil, nil, nil)
}

func events(data ...string) string {
	var out strings.Builder
	for _, v := range data {
		fmt.Fprintf(&out, "data: %s\n\n", v)
	}
	return out.String()
}

const chatStop = `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
const chatTools = `{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
const responseStart = `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"one","name":"read"}}`
const responseDone = `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"one","name":"read","arguments":"{\"path\":\"ok\"}"}}`
const responseEnd = `{"type":"response.completed","response":{"status":"completed"}}`

// Port of "chat completions owns fragmented interleaved tools and results
// independently" and the usage-trailer cases in chat_completions_protocol.zig.
func TestFragmentedChatTools(t *testing.T) {
	fixture := events(
		`{"choices":[{"delta":{"content":"look","tool_calls":[{"index":1,"id":"two","function":{"name":"sh","arguments":"{"}},{"index":0,"id":"one","function":{"name":"re","arguments":"{\"path\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"ad","arguments":"\"ok\"}"}},{"index":1,"function":{"name":"ell","arguments":"}"}}]}}]}`,
		chatTools, `{"choices":[{"index":0,"delta":{}}],"usage":{"total_tokens":20}}`, "[DONE]")
	var printed strings.Builder
	msg, err := readStream(strings.NewReader(fixture), false, func(s string) { printed.WriteString(s) })
	want := []model.Call{{ID: "one", Name: "read", Arguments: `{"path":"ok"}`}, {ID: "two", Name: "shell", Arguments: "{}"}}
	if err != nil || msg.Content != "look" || printed.String() != "look" || !reflect.DeepEqual(msg.Calls, want) {
		t.Fatalf("got %#v %v", msg, err)
	}
}

// Port of "Responses completed item replaces progressive arguments" and
// "Responses text finalization reads terminal-only messages".
func TestResponsesCompletion(t *testing.T) {
	fixture := events(responseStart, `{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc","delta":"{\"path\":"}`, responseDone,
		`{"type":"response.completed","response":{"output":[{"type":"function_call","call_id":"one","name":"read","arguments":"{\"path\":\"ok\"}"},{"type":"message","content":[{"type":"output_text","text":"Looking."}]}]}}`)
	var printed strings.Builder
	msg, err := readStream(strings.NewReader(fixture), true, func(s string) { printed.WriteString(s) })
	if err != nil || msg.Content != "Looking." || printed.String() != msg.Content || len(msg.Calls) != 1 || msg.Calls[0].Arguments != `{"path":"ok"}` {
		t.Fatalf("got %#v %v", msg, err)
	}
}

func TestStreamNeverReturnsUnfinishedCalls(t *testing.T) {
	chatCall := `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"one","function":{"name":"read","arguments":"{}"}}]}}]}`
	for _, tc := range []struct {
		name  string
		codex bool
		data  []string
	}{
		{"unfinished call at EOF", false, []string{chatCall}},
		{"no finish", false, []string{chatCall, "[DONE]"}},
		{"inconsistent finish", false, []string{chatCall, chatStop, "[DONE]"}},
		{"output limit", false, []string{chatCall, `{"choices":[{"finish_reason":"length"}]}`, "[DONE]"}},
		{"provider failure", false, []string{chatCall, `{"error":{"message":"secret-detail"}}`}},
		{"codex no completion", true, []string{responseStart, responseDone}},
		{"codex truncated arguments", true, []string{responseStart, responseEnd}},
		{"codex failed", true, []string{responseStart, responseDone, `{"type":"response.failed"}`}},
		{"codex conflicting call", true, []string{responseStart, responseDone, strings.Replace(responseDone, `"one"`, `"two"`, 1), responseEnd}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := readStream(strings.NewReader(events(tc.data...)), tc.codex, nil)
			if err == nil || len(msg.Calls) > 0 || strings.Contains(err.Error(), "secret-detail") {
				t.Fatalf("got %#v %v", msg, err)
			}
		})
	}
}

func TestTurnHistoryAndCancellation(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			received := make(chan struct{})
			client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body object
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				encoded, _ := json.Marshal(body)
				for _, key := range []string{"old-call", "read", "read result", "instruction", "description"} {
					if !strings.Contains(string(encoded), key) {
						t.Errorf("missing %q in %s", key, encoded)
					}
				}
				if body["stream"] != true || body["model"] != "fixture" || r.Header.Get("Authorization") != "Bearer synthetic" {
					t.Error("incorrect request")
				}
				if protocol == "codex" && (r.URL.Path != "/responses" || body["store"] != false || body["input"] == nil) {
					t.Error("invalid Responses request")
				}
				if protocol == "chat" && (r.URL.Path != "/chat/completions" || body["messages"] == nil) {
					t.Error("invalid Chat request")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				close(received)
				<-r.Context().Done()
			}))

			c := Client{BaseURL: "http://fixture", HTTP: client, Protocol: protocol, Model: "fixture", APIKey: "synthetic"}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := c.Turn(ctx, []model.Message{{Role: "system", Content: "instruction"}, {Role: "assistant", Calls: []model.Call{{ID: "old-call", Name: "read", Arguments: "{}"}}}, {Role: "tool", ToolCallID: "old-call", Content: "read result"}}, []model.Tool{{Name: "read", Description: "description", Parameters: object{"type": "object"}}}, nil)
				done <- err
			}()
			select {
			case <-received:
				cancel()
			case <-ctx.Done():
				t.Fatal("provider never received request")
			}
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestInvalidStreamFrameCodes(t *testing.T) {
	for _, tc := range []struct{ protocol, configured, duplicate, deep string }{
		{"chat", "", "InvalidChunk", "JsonTooDeep"},
		{"codex", "", "InvalidOpenAICodexSseEvent", "InvalidOpenAICodexSseEvent"},
		{"local", "openai-responses", "InvalidResponsesEvent", "InvalidResponsesEvent"},
		{"local", "anthropic-messages", "InvalidEvent", "JsonTooDeep"},
	} {
		for _, input := range []struct{ wire, code string }{
			{`{"type":"a","type":"b"}`, tc.duplicate}, {strings.Repeat("[", 65), tc.deep},
		} {
			client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, events(input.wire))
			}))
			c := Client{BaseURL: "http://fixture", HTTP: client, Protocol: tc.protocol, Model: "fixture", APIKey: "synthetic"}
			if tc.configured != "" {
				c.Connection = &profile.ModProvider{Name: "local", Protocol: tc.configured, BaseURL: "http://localhost/v1"}
			}
			_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil)
			var code StreamDecodeError
			var retry *model.RetryFailure
			if !errors.As(err, &code) || string(code) != input.code || errors.As(err, &retry) {
				t.Fatalf("%s/%s: want %s, got %v", tc.protocol, tc.configured, input.code, err)
			}
		}
	}
}

func TestResponsesStreamSizeLimits(t *testing.T) {
	// The same ignored line fits Codex but exceeds the Grok and configured limits.
	wire := ":" + strings.Repeat("x", 1<<20) + "\n" + events(responseEnd)
	for _, tc := range []struct {
		protocol string
		code     StreamDecodeError
	}{
		{"codex", ""}, {"grok", "XaiGrokSseEventTooLarge"}, {"openai-responses", "ResponsesEventTooLarge"}, {"chat", "EventTooLarge"},
	} {
		_, err := readModelStream(strings.NewReader(wire), tc.protocol, "", nil, nil, nil, nil)
		if tc.code == "" {
			if err != nil {
				t.Fatal(tc.protocol, err)
			}
		} else if err != tc.code {
			t.Fatal(tc.protocol, tc.code, err)
		}
	}
}

func TestRequestErrorProtectsCredentials(t *testing.T) {
	const marker = "synthetic-secret-marker"
	client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		io.WriteString(w, marker)
	}))
	c := Client{BaseURL: "http://fixture", HTTP: client, APIKey: marker, Model: "fixture"}
	_, err := c.Turn(context.Background(), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "503") || strings.Contains(err.Error(), marker) {
		t.Fatalf("unexpected request error %v", err)
	}
}

func TestCodexRequestIncludesDeveloperInstructions(t *testing.T) {
	history := []model.Message{{Role: "system", Content: "first"}, {Role: "system", Content: "second"}, {Role: "user", Content: "prompt"}, {Role: "assistant", Content: "answer"}}
	got, err := (&Client{Protocol: "codex"}).requestBody("fixture", "http://server", history, nil)
	if err != nil {
		t.Fatal(err)
	}
	parts := got["input"].([]object)
	want := []object{
		{"role": "developer", "content": []object{{"type": "input_text", "text": "first\n\nsecond"}}},
		{"role": "user", "content": []object{{"type": "input_text", "text": "prompt"}}},
		{"type": "message", "role": "assistant", "status": "completed", "content": []object{{"type": "output_text", "text": "answer", "annotations": []string{}}}},
	}
	if !reflect.DeepEqual(parts, want) || got["instructions"] != nil {
		t.Fatalf("got %#v", got)
	}
}

func TestCodexReplayAndReviewer(t *testing.T) {
	const reasoning = `{"type":"reasoning","id":"rs","summary":[],"encrypted_content":"opaque-fixture"}`
	request := make(chan object, 5)
	client := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body object
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		request <- body
		if r.URL.Path == "/chat/completions" {
			io.WriteString(w, events(chatStop, "[DONE]"))
			return
		}
		io.WriteString(w, events(`{"type":"response.completed","response":{"status":"completed","output":[`+reasoning+`]}}`))
	}))
	c := Client{Protocol: "codex", BaseURL: "http://fixture", HTTP: client, APIKey: "synthetic", Model: "conversation"}
	ctx := context.Background()
	first, err := c.Turn(ctx, nil, nil, nil)
	if err != nil || first.Codex == nil {
		t.Fatalf("missing replay %v", err)
	}
	<-request
	history := []model.Message{first}
	expect := func(wantModel string, replay bool) {
		t.Helper()
		got := <-request
		raw, _ := json.Marshal(got)
		if got["model"] != wantModel || strings.Contains(string(raw), "opaque-fixture") != replay {
			t.Fatalf("request %#v", got)
		}
	}
	if _, err = c.Turn(ctx, history, nil, nil); err != nil {
		t.Fatal(err)
	}
	expect("conversation", true)
	if _, err = c.ReviewTurn(ctx, history); err != nil {
		t.Fatal(err)
	}
	expect("gpt-5.6-luna", false)
	c.Protocol = "chat"
	if _, err = c.ReviewTurn(ctx, history); err != nil {
		t.Fatal(err)
	}
	expect("conversation", false)
}

func TestResponsesMultiPart(t *testing.T) {
	// The same text can appear in a delta, a part snapshot, an item snapshot,
	// and again in the completed response.
	fixture := events(
		`{"type":"response.output_text.delta","item_id":"m","delta":"Hel"}`,
		`{"type":"response.output_text.done","item_id":"m","text":"Hello"}`,
		`{"type":"response.content_part.done","item_id":"m","content_index":1,"part":{"type":"refusal","refusal":"!"}}`,
		`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","id":"m","content":[{"type":"output_text","text":"Hello"},{"type":"refusal","refusal":"!"}]},{"type":"message","content":[{"type":"output_text","text":"Next"}]}]}}`)
	var printed strings.Builder
	msg, err := readStream(strings.NewReader(fixture), true, func(s string) { printed.WriteString(s) })
	if err != nil || msg.Content != "Hello!\n\nNext" || printed.String() != msg.Content {
		t.Fatalf("got %q %v", msg.Content, err)
	}
}

// Mirrors fx's optional Chat Completions usage-detail cases. Invalid or absent
// details leave a prior observation intact and never invalidate the answer.
func TestChatCachedUsage(t *testing.T) {
	for _, tc := range []struct {
		details string
		want    int64
	}{
		{`{"cached_tokens":0}`, 0}, {`{"cached_tokens":10}`, 10}, {`{"cached_tokens":11}`, 4},
		{`{"cached_tokens":-1}`, 4}, {`{"cached_tokens":"3"}`, 4}, {`{"cached_tokens":1.5}`, 4},
		{"null", 4}, {`[]`, 4},
	} {
		stream := events(chatStop, `{"choices":[],"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":4}}}`,
			`{"choices":[],"usage":{"prompt_tokens_details":`+tc.details+`}}`, "[DONE]")
		msg, err := readStream(strings.NewReader(stream), false, nil)
		if err != nil || msg.Usage == nil || msg.Usage.CacheRead == nil || *msg.Usage.CacheRead != tc.want {
			t.Fatal(tc, err, msg.Usage)
		}
	}
}

func TestToolImageBatchAndInputLimits(t *testing.T) {
	im := model.Image{MediaType: "image/png", Base64: "cG5n", Width: 3420, Height: 2224}
	calls := []model.Call{{ID: "one", Name: "read_file", Arguments: "{}"}, {ID: "two", Name: "read_file", Arguments: "{}"}}
	h := []model.Message{{Role: "assistant", Calls: calls}, {Role: "tool", ToolCallID: "one", Content: "one", Images: []model.Image{im}}, {Role: "tool", ToolCallID: "two", Content: "two", Images: []model.Image{im}}}
	body, err := (&Client{Protocol: "chat"}).requestBody("m", "", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	messages := body["messages"].([]object)
	if len(messages) != 4 || messages[1]["role"] != "tool" || messages[2]["role"] != "tool" || messages[3]["role"] != "user" || len(messages[3]["content"].([]object)) != 3 {
		t.Fatal(messages)
	}
	textOnly := false
	projected := projectToolImageRoute(h, &textOnly, false)
	if len(projected[1].Images) != 0 || !strings.Contains(projected[1].Content, "does not accept inline images") || len(h[1].Images) != 1 {
		t.Fatal(projected)
	}
	h = append(h, model.Message{Role: "user", Images: make([]model.Image, 19)})
	projected = projectRequestImages(h)
	if len(projected[2].Images) != 0 || !strings.Contains(projected[2].Content, "2000 per side") || len(h[2].Images) != 1 {
		t.Fatal(projected)
	}
}

func TestLengthCutKeepsOnlyEarlierAnnouncedCalls(t *testing.T) {
	chat := events(`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"one","function":{"name":"read","arguments":"{}"}},{"index":0,"id":"two","function":{"name":"edit","arguments":"{}"}}]},"finish_reason":"length"}]}`, "[DONE]")
	msg, err := readStream(strings.NewReader(chat), false, nil)
	if !errors.Is(err, model.ErrOutputLimit) || len(msg.Calls) != 0 || msg.OutputCut == nil || msg.OutputCut.Skipped != 2 || msg.OutputCut.FirstTool != "edit" {
		t.Fatalf("chat reply %#v, error %v", msg, err)
	}

	responses := events(responseStart,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"two","name":"edit"}}`,
		`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","call_id":"one","name":"read","arguments":"{}","status":"completed"},{"type":"function_call","call_id":"two","name":"edit","arguments":"{}","status":"incomplete"}]}}`)
	for _, wire := range []string{responses, strings.Replace(responses, `,"status":"completed"`, "", 1)} {
		msg, err = readStream(strings.NewReader(wire), true, nil)
		if !errors.Is(err, model.ErrOutputLimit) || len(msg.Calls) != 1 || msg.Calls[0].ID != "one" || msg.OutputCut == nil || msg.OutputCut.Skipped != 1 || msg.OutputCut.FirstTool != "edit" {
			t.Fatalf("Responses reply %#v, error %v", msg, err)
		}
	}
}

func TestCutStartCapacity(t *testing.T) {
	var frames []string
	anthropic := []string{`{"type":"message_start","message":{}}`}
	google := []string{`{"event_type":"interaction.created","interaction":{"id":"i"}}`}
	for i := 0; i < 65; i++ {
		anthropic = append(anthropic, fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":"id%d","name":"edit","input":{}}}`, i, i), fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
		google = append(google, fmt.Sprintf(`{"event_type":"step.start","index":%d,"step":{"type":"function_call","id":"id%d","name":"edit","arguments":{}}}`, i, i), fmt.Sprintf(`{"event_type":"step.stop","index":%d}`, i))
		frames = append(frames, fmt.Sprintf(`{"type":"response.output_item.added","output_index":%d,"item":{"type":"function_call","name":"edit","call_id":"id%d","arguments":"{}"}}`, i, i))
	}
	frames = append(frames, `{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`)
	anthropic = append(anthropic, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`, `{"type":"message_stop"}`)
	google = append(google, `{"event_type":"interaction.completed","interaction":{"id":"i","status":"incomplete"}}`)
	check := func(msg model.Message, err error) {
		t.Helper()
		if !errors.Is(err, model.ErrOutputLimit) || len(msg.Calls) != 63 || msg.Calls[62].ID != "id62" || msg.OutputCut == nil || msg.OutputCut.Skipped != 2 {
			t.Errorf("kept %d, cut %+v, err %v", len(msg.Calls), msg.OutputCut, err)
		}
	}
	check(readStream(strings.NewReader(events(frames...)), true, nil))
	check(readAnthropic(strings.NewReader(events(anthropic...)), nil, true))
	check(readGoogleReply(strings.NewReader(events(google...)), nil, GoogleDefaultModel, true, context.Background(), nil, nil))
}

func TestResponsesDoneTerminalStatus(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","delta":"words"}`
	for _, tc := range []struct {
		response string
		want     error
	}{
		{`{}`, nil},
		{`{"status":"completed"}`, nil},
		{`{"incomplete_details":{"reason":"max_output_tokens"}}`, model.ErrOutputLimit},
		{`{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, model.ErrOutputLimit},
		{`{"status":"running"}`, errInvalid},
		{`null`, errInvalid},
	} {
		wire := events(delta, `{"type":"response.done","response":`+tc.response+`}`)
		msg, err := readStream(strings.NewReader(wire), true, nil)
		if !errors.Is(err, tc.want) || tc.want != errInvalid && msg.Content != "words" {
			t.Fatal(tc.response, msg, err)
		}
	}
}

func TestResponsesAssignsToolCallIDs(t *testing.T) {
	var frames []string
	for i, id := range []string{"same", "same", "", " ", strings.Repeat("i", 257), "gx_call_1"} {
		item := object{"type": "function_call", "name": "read_file", "arguments": "{}"}
		if i != 2 {
			item["call_id"] = id
		}
		frame, err := json.Marshal(object{"type": "response.output_item.done", "output_index": i, "item": item})
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, strings.Replace(string(frame), "response.output_item.done", "response.output_item.added", 1), string(frame))
	}
	msg, err := readStream(strings.NewReader(events(append(frames, responseEnd)...)), true, nil)
	var ids []string
	for _, c := range msg.Calls {
		ids = append(ids, c.ID)
	}
	if err != nil || !reflect.DeepEqual(ids, []string{"same", "gx_call_2", "gx_call_3", "gx_call_4", "gx_call_5", "gx_call_1"}) {
		t.Fatal(ids, err)
	}
}

func TestChatFragmentedCallIdentity(t *testing.T) {
	delta := func(id string) string {
		return fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":%q}]}}]}`, id)
	}
	first := `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"{}"}}]}}]}`
	oversized := strings.Repeat("x", 257)
	for _, parts := range [][]string{{oversized, "valid"}, {"valid", oversized}} {
		msg, err := readStream(strings.NewReader(events(first, delta(parts[0]), delta(parts[1]), chatTools)), false, nil)
		if err != nil || len(msg.Calls) != 1 || msg.Calls[0].ID != "valid" {
			t.Fatal(msg, err)
		}
	}
	conflictingIndex := `{"choices":[{"delta":{"tool_calls":[{"index":0},{"index":0}]}}]}`
	for _, invalid := range []string{delta("changed"), conflictingIndex} {
		msg, err := readStream(strings.NewReader(events(first, delta("valid"), invalid, chatTools)), false, nil)
		if err == nil || len(msg.Calls) != 0 {
			t.Fatal(msg, err)
		}
	}
}

func TestChatToolBatchAdmission(t *testing.T) {
	call := func(i int, name, args string) string {
		return fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":%d,"function":{"name":%q,"arguments":%q}}]}}]}`, i, name, args)
	}
	fullName := strings.Repeat("x", 127) + "."
	fullArgs := `{"x":"` + strings.Repeat("a", (1<<20)-8) + `"}`
	valid := call(0, "MCP.tool-1_x", "{}")
	for _, tc := range []struct {
		name   string
		frames []string
		want   int
	}{
		{"dotted", []string{valid}, 1},
		{"split past gap", []string{call(1, "t", "{}"), valid}, 2},
		{"empty", []string{valid, call(1, "", "{}")}, 0},
		{"invalid sibling", []string{valid, call(1, "bad/name", "{}")}, 0},
		{"non ascii", []string{call(0, "café", "{}")}, 0},
		{"sparse", []string{valid, call(2, "valid", "{}")}, 0},
		{"large index", []string{call(128, "read", "{}")}, 0},
		{"exact limits", []string{call(0, fullName[:127], fullArgs[:500]), call(0, ".", fullArgs[500:])}, 1},
		{"name too long", []string{call(0, fullName, "{"), call(0, "x", "}")}, 0},
		{"arguments too long", []string{call(0, "read", fullArgs[:500]), call(0, "", fullArgs[500:]+" ")}, 0},
		{"max depth", []string{call(0, "read", `{"x":`+strings.Repeat("[", 63)+"0"+strings.Repeat("]", 63)+"}")}, 1},
		{"excess depth", []string{call(0, "read", `{"x":`+strings.Repeat("[", 64)+"0"+strings.Repeat("]", 64)+"}")}, 0},
		{"quoted brackets", []string{call(0, "read", `{"x":"\"`+strings.Repeat("[", 100)+`"}`)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply, err := readStream(strings.NewReader(events(append(tc.frames, chatTools)...)), false, nil)
			if (err == nil) != (tc.want != 0) || len(reply.Calls) != tc.want {
				t.Fatal(len(reply.Calls), err)
			}
		})
	}
	batch := make([]string, 128)
	for i := range batch {
		batch[i] = call(i, "read_file", "{}")
	}
	reply, err := readStream(strings.NewReader(events(append(batch, chatTools)...)), false, nil)
	if err != nil || len(reply.Calls) != 128 {
		t.Fatal(len(reply.Calls), err)
	}
}

func TestFunctionCallArgumentDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		raw, failure string
		offset       int
	}{
		{"", "truncated", 0},
		{"  {\"é\":", "truncated", 8},
		{"{\"é\":!}", "syntax_error", 6},
		{"{} tail", "syntax_error", 3},
		{`{"nested":[{"x":1,"\u0078":2}]}`, "rejected_value", -1},
		{"42", "", -1}, {"true", "", -1}, {"null", "", -1}, {"[]", "", -1},
	} {
		call := functionCall("id", "tool", tc.raw, 256)
		var envelope struct {
			Error struct {
				Type    string
				Name    string `json:"tool_name"`
				Details *struct {
					Failure string
					Bytes   int  `json:"received_bytes"`
					Offset  *int `json:"error_offset"`
				}
			}
		}
		if call.Arguments != "{}" || json.Unmarshal([]byte(call.ArgumentError), &envelope) != nil || envelope.Error.Type != "tool_execution_failed" || envelope.Error.Name != "tool" {
			t.Fatalf("%q: %+v", tc.raw, call)
		}
		d := envelope.Error.Details
		if tc.failure == "" {
			if d != nil {
				t.Fatalf("%q: unexpected details %+v", tc.raw, d)
			}
			continue
		}
		if d == nil || d.Failure != tc.failure || d.Bytes != len(tc.raw) || (d.Offset == nil) != (tc.offset < 0) || d.Offset != nil && *d.Offset != tc.offset {
			t.Fatalf("%q: %s", tc.raw, call.ArgumentError)
		}
	}
}

func TestStreamProgressBeforeToolCompletion(t *testing.T) {
	const arg = `{"path":"ok"}`
	for _, tc := range []struct {
		protocol, wire       string
		reasoning, arguments uint64
	}{
		{"chat", events(`{"choices":[{"delta":{"reasoning":"thinking","tool_calls":[{"index":0,"id":"one","function":{"name":"read","arguments":"{\"path\":\"ok\"}"}}]}}]}`, chatTools, "[DONE]"), 2, model.TextTokens(arg)},
		{"openai-responses", events(`{"type":"response.reasoning_summary_text.delta","output_index":1,"delta":"thinking"}`, responseStart, `{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"path\":"}`, responseDone, responseEnd), 2, model.TextTokens(arg)},
		{"anthropic", anthropicFixture(t, "tool_call"), 0, model.TextTokens(`{"path":"/home/user/note.txt"}`)},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			var gotR, gotA uint64
			starts := 0
			report := func(r, a uint64) {
				if a > 0 && starts != 1 {
					t.Fatal("tool arguments arrived before the tool announcement")
				}
				gotR, gotA = r, a
			}
			ctx := WithToolStreamStart(model.WithStreamProgress(context.Background(), report), func() { starts++ })
			emit := func(text string) { t.Fatalf("metadata reached assistant output: %q", text) }
			var err error
			if tc.protocol == "anthropic" {
				_, err = readAnthropicReply(strings.NewReader(tc.wire), emit, true, nil, "", ctx, nil, nil)
			} else {
				_, err = readModelStreamContext(ctx, strings.NewReader(tc.wire), tc.protocol, "", emit, nil, nil)
			}
			if starts != 1 {
				t.Fatalf("tool announcements: %d", starts)
			}
			if err != nil || gotR != tc.reasoning || gotA != tc.arguments {
				t.Fatalf("reasoning=%d arguments=%d error=%v", gotR, gotA, err)
			}
		})
	}
}

func TestReviewReadToolUsesReviewerModelAndReplaysResults(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			var rounds atomic.Int32
			httpClient := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				round := rounds.Add(1)
				var body object
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					http.Error(w, "invalid fixture request", 400)
					return
				}
				raw, _ := json.Marshal(body)
				if protocol == "codex" && body["model"] != codexReviewer {
					t.Errorf("review model %v", body["model"])
				}
				if round == 1 {
					if !strings.Contains(string(raw), `"name":"read_prior_result"`) {
						t.Errorf("read tool missing %s", raw)
					}
					if protocol == "codex" {
						io.WriteString(w, events(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"read-1","name":"read_prior_result"}}`, `{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"read-1","name":"read_prior_result","arguments":"{}"}]}}`))
					} else {
						io.WriteString(w, events(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read-1","function":{"name":"read_prior_result","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"))
					}
				} else {
					if !strings.Contains(string(raw), "stored range fixture") {
						t.Errorf("result missing %s", raw)
					}
					if protocol == "codex" {
						io.WriteString(w, events(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"decision"}]}]}}`))
					} else {
						io.WriteString(w, events(chatStop, "[DONE]"))
					}
				}
			}))
			c := Client{Protocol: protocol, BaseURL: "http://fixture", HTTP: httpClient, APIKey: "synthetic", Model: "conversation"}
			h := []model.Message{{Role: "user", Content: "review fixture"}}
			tool := model.Tool{Name: "read_prior_result", Parameters: map[string]any{"type": "object"}}
			reply, err := c.ReviewWithTools(context.Background(), h, []model.Tool{tool})
			if err != nil || len(reply.Calls) != 1 {
				t.Fatalf("read request: %#v %v", reply, err)
			}
			h = append(h, reply, model.Message{Role: "tool", ToolCallID: reply.Calls[0].ID, Content: "stored range fixture"})
			if _, err := c.ReviewWithTools(context.Background(), h, nil); err != nil {
				t.Fatal(err)
			}
			if rounds.Load() != 2 {
				t.Fatal(rounds.Load())
			}
		})
	}
}

func TestReasoningUsageFromProviderStreams(t *testing.T) {
	tests := []struct {
		name string
		read func() (model.Message, error)
	}{
		{"chat", func() (model.Message, error) {
			return readStream(strings.NewReader(events(chatStop, `{"choices":[],"usage":{"completion_tokens":7,"completion_tokens_details":{"reasoning_tokens":3}}}`, "[DONE]")), false, nil)
		}},
		{"responses", func() (model.Message, error) {
			return readStream(strings.NewReader(events(`{"type":"response.completed","response":{"status":"completed","usage":{"output_tokens":7,"output_tokens_details":{"reasoning_tokens":3}}}}`)), true, nil)
		}},
		{"gateway", func() (model.Message, error) {
			return readGatewayReply(strings.NewReader(events(`{"type":"finish","finishReason":{"unified":"stop"},"usage":{"outputTokens":{"total":7,"reasoning":3}}}`)), nil, "fixture")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := tc.read()
			if err != nil || msg.Usage == nil || msg.Usage.Reasoning == nil || *msg.Usage.Reasoning != 3 || msg.Usage.Output == nil || *msg.Usage.Output != 7 {
				t.Fatalf("usage %#v, error %v", msg.Usage, err)
			}
		})
	}
}

func TestResponsesToolLimits(t *testing.T) {
	large := "{" + strings.Repeat(" ", maxResponsesArgumentBytes-2) + "}"
	client := Client{Protocol: "codex"}
	call := model.Call{ID: "id", Name: "read", Arguments: large}
	replay := func(calls []model.Call) error {
		_, err := client.buildRequest("fixture", "", "", []model.Message{{Role: "assistant", Calls: calls}}, nil, nil)
		return err
	}
	batch := make([]model.Call, maxResponsesToolCalls)
	for i := range batch {
		batch[i] = model.Call{ID: fmt.Sprint(i), Name: "read", Arguments: "{}"}
	}
	if err := replay(batch); err != nil {
		t.Fatal(err)
	}
	if err := replay(append(batch, call)); err != StreamDecodeError("OpenAICodexToolCallLimitExceeded") {
		t.Fatal(err)
	}
	call.ID, call.Name = strings.Repeat("i", maxResponsesIdentityBytes), strings.Repeat("n", maxResponsesIdentityBytes)
	if err := replay([]model.Call{call}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"id", "name", "arguments"} {
		c := call
		want := StreamDecodeError("OpenAICodexToolCallLimitExceeded")
		switch field {
		case "id":
			c.ID += "i"
		case "name":
			c.Name += "n"
		case "arguments":
			c.Arguments += " "
			want = "OpenAICodexToolArgumentsTooLarge"
		}
		if err := replay([]model.Call{c}); err != want {
			t.Fatal(field, err)
		}
	}
	for _, excess := range []bool{false, true} {
		args := large
		if excess {
			args += " "
		}
		final := fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"one","name":"read","arguments":%q}]}}`, args)
		msg, err := readStream(strings.NewReader(events(responseStart, final)), true, nil)
		if excess {
			if len(msg.Calls) != 0 || err != StreamDecodeError("OpenAICodexToolArgumentsTooLarge") {
				t.Fatal(len(msg.Calls), err)
			}
		} else if err != nil || len(msg.Calls) != 1 || msg.Calls[0].Arguments != large {
			t.Fatal(len(msg.Calls), err)
		}
	}
	// No individual delta is near the Grok frame limit. Together they exceed the call budget.
	piece := strings.Repeat(" ", (1<<20)-200)
	wire := events(responseStart) + strings.Repeat(events(fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":0,"delta":%q}`, piece)), 5)
	msg, err := readModelStream(strings.NewReader(wire), "grok", "", nil, nil, nil, nil)
	if len(msg.Calls) != 0 || err != StreamDecodeError("XaiGrokToolArgumentsTooLarge") {
		t.Fatal(len(msg.Calls), err)
	}
}

func TestResponsesRepeatedToolSnapshots(t *testing.T) {
	final := `{"type":"response.function_call_arguments.done","output_index":0,"arguments":"{ \"path\" : \"ok\" }"}`
	msg, err := readStream(strings.NewReader(events(responseStart, final, responseDone, `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc"}}`, responseEnd)), true, nil)
	if err != nil || len(msg.Calls) != 1 || msg.Calls[0].Arguments != `{ "path" : "ok" }` {
		t.Fatal(msg.Calls, err)
	}
}

func TestResponsesRequestValidatesSavedArguments(t *testing.T) {
	for _, tc := range []struct {
		args          string
		hosted, valid bool
	}{
		{"[]", false, false}, {"42", false, false}, {"null", false, false}, {"true", false, false}, {`"text"`, false, false}, {"{]", false, false}, {"{} trailing", false, false}, {`{"x":1,"x":2}`, false, false},
		{`{"x":` + strings.Repeat("[", 256) + strings.Repeat("]", 256) + "}", false, false},
		{"[]", true, true}, {" \n{\"x\":[null]}\t", false, true},
	} {
		var gotRequest atomic.Bool
		c := Client{Protocol: "codex", Model: "fixture", BaseURL: "http://fixture", APIKey: "synthetic", HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotRequest.Store(true)
			var req struct {
				Input []struct{ Type, Arguments string }
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			found := false
			for _, item := range req.Input {
				if item.Type == "function_call" {
					found = true
					if item.Arguments != tc.args {
						t.Errorf("replayed %q, want %q", item.Arguments, tc.args)
					}
				}
			}
			if !found {
				t.Error("missing replayed function call")
			}
			fmt.Fprint(w, events(responseEnd))
		}))}
		history := []model.Message{{Role: "assistant", Calls: []model.Call{{ID: "id", Name: "read", Arguments: tc.args, ProviderExecuted: tc.hosted}}}, {Role: "tool", ToolCallID: "id", Content: "prior result"}, {Role: "user", Content: "continue"}}
		_, err := c.Turn(context.Background(), history, nil, nil)
		if gotRequest.Load() != tc.valid || tc.valid && err != nil || !tc.valid && err != StreamDecodeError("InvalidToolArguments") {
			t.Fatalf("valid=%v, sent=%v, err=%v", tc.valid, gotRequest.Load(), err)
		}
	}
}

func TestResponsesReplayStateErrors(t *testing.T) {
	for _, tc := range []struct{ protocol, tooLarge, invalid string }{
		{"codex", "OpenAICodexProviderStateTooLarge", "InvalidOpenAICodexProviderState"},
		{"grok", "XaiGrokProviderStateTooLarge", "InvalidXaiGrokProviderState"},
		{"local", "ProviderStateTooLarge", "InvalidProviderState"},
	} {
		c := Client{Protocol: tc.protocol}
		if tc.protocol == "local" {
			c.Connection = &profile.ModProvider{Protocol: "openai-responses"}
		}
		for _, input := range []struct{ parts, code string }{{strings.Repeat(" ", (4<<20)+1), tc.tooLarge}, {`[{"type":"reasoning","type":"reasoning"}]`, tc.invalid}} {
			binding := "origin"
			if c.Connection != nil {
				binding = c.SessionConnectionID()
			}
			history := []model.Message{{Role: "assistant", Codex: &model.CodexReplay{Parts: input.parts, Model: "m", EndpointHash: binding}}}
			_, err := c.buildRequest("m", binding, "", history, nil, nil)
			if err != StreamDecodeError(input.code) {
				t.Fatal(tc.protocol, input.code, err)
			}
		}
	}
}

func TestResponsesReusedIDsAcrossTurns(t *testing.T) {
	history := []model.Message{{Role: "assistant", Calls: []model.Call{{ID: "dup", Name: "read", Arguments: `{"path":"old"}`}}}, {Role: "tool", ToolCallID: "dup", Content: "done"}, {Role: "tool", ToolCallID: "gx_call_1", Content: "earlier"}, {Role: "user", Content: "again"}}
	ctx := WithCompactedCalls(context.Background(), []model.Call{{ID: "gx_call_2", Name: "other", Arguments: "{}"}})
	items := []object{}
	var frames []string
	for i, args := range []string{`{"path":"new"}`, `{"request":{"path":"old"}}`, `{"path":"old"}`, "{}"} {
		id := "dup"
		if i == 3 {
			id = "gx_call_3"
		}
		start, _ := json.Marshal(object{"type": "response.output_item.added", "output_index": i, "item": object{"type": "function_call", "call_id": id, "name": "read"}})
		frames = append(frames, string(start))
		items = append(items, object{"type": "function_call", "call_id": id, "name": "read", "arguments": args})
	}
	raw, _ := json.Marshal(object{"type": "response.completed", "response": object{"output": items}})
	c := Client{Protocol: "codex", Model: "fixture", BaseURL: "http://fixture", APIKey: "synthetic", HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, events(append(frames, string(raw))...)) }))}
	msg, err := c.Turn(ctx, history, nil, nil)
	if err != nil || len(msg.Calls) != 4 {
		t.Fatal(err, msg.Calls)
	}
	for i, id := range []string{"gx_call_4", "dup", "gx_call_5", "gx_call_3"} {
		call := msg.Calls[i]
		if call.ID != id || (call.GatewayRepeatOf == "dup") != (i == 1) {
			t.Fatal(msg.Calls)
		}
	}
}

func TestRepeatedCallArgumentDepth(t *testing.T) {
	for _, depth := range []int{62, 63, 300} {
		value := strings.Repeat("[", depth) + strings.Repeat("]", depth)
		bare := `{"a":` + value + "}"
		encoded, err := json.Marshal(bare)
		if err != nil {
			t.Fatal(err)
		}
		if !sameRepeatArguments(bare, `{ "a" : `+value+" }") {
			t.Errorf("depth %d: equivalent unwrapped arguments did not match", depth)
		}
		if sameRepeatArguments(bare, `{"request":`+bare+"}") != (depth+2 <= 64) {
			t.Errorf("depth %d: object wrapper depth check", depth)
		}
		if sameRepeatArguments(bare, `{"request":`+string(encoded)+"}") != (depth+1 <= 64) {
			t.Errorf("depth %d: encoded wrapper depth check", depth)
		}
	}
}

func TestResponsesSummaryOutputIdentity(t *testing.T) {
	for _, event := range []string{"response.reasoning_summary_text.delta", "response.reasoning_summary_part.done", "response.reasoning_text.delta"} {
		t.Run(event, func(t *testing.T) {
			wire := events(`{"type":"response.output_text.delta","output_index":0,"delta":"answer"}`, `{"type":"`+event+`","output_index":0,"delta":"wrong"}`, responseEnd)
			ctx := model.WithReasoningSummary(context.Background(), func(text string) { t.Fatalf("unexpected summary %q", text) })
			if _, err := readModelStreamContext(ctx, strings.NewReader(wire), "codex", "", nil, nil, nil); !errors.Is(err, errInvalid) {
				t.Fatalf("conflicting output kind: %v", err)
			}
		})
	}
}

func TestResponsesRequiresAnnouncedToolCalls(t *testing.T) {
	const call = `{"type":"function_call","call_id":"write","name":"write_file","arguments":"{}"}`
	for _, protocol := range []string{"codex", "grok", "openai-responses"} {
		for _, ending := range []string{
			`{"type":"response.output_item.done","output_index":0,"item":` + call + `}`,
			`{"type":"response.completed","response":{"output":[` + call + `]}}`,
			`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"},"output":[` + call + `]}}`,
		} {
			msg, err := readModelStream(strings.NewReader(events(ending, responseEnd)), protocol, "", nil, nil, nil, nil)
			if err != StreamDecodeError("ResponsesToolCallConflict") || len(msg.Calls) != 0 {
				t.Errorf("%s %s: got %v and %d calls", protocol, ending, err, len(msg.Calls))
			}
		}
	}
}

func TestReadPreviewLifecycle(t *testing.T) {
	start := strings.Replace(responseStart, `"read"`, `"read_file"`, 1)
	done := strings.Replace(responseDone, `"read"`, `"read_file"`, 1)
	delta := `{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"path\":\"ok\""}`
	chat := events(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"one","function":{"name":"read_","arguments":"{\"path\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"file","arguments":"\"ok\"}"}}]}}]}`, chatTools, "[DONE]")
	for _, tc := range []struct {
		protocol, wire string
		interrupted    bool
	}{
		{"chat", chat, false}, {"codex", events(start, delta, done, responseEnd), false},
		{"openai-responses", events(start, delta), true},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			var seen []string
			ctx := model.WithToolPreview(context.Background(), func(name, prefix string) bool {
				if name == "" {
					seen = append(seen, "clear")
					return false
				}
				if name == "read_file" && strings.Contains(prefix, `"ok"`) {
					seen = append(seen, "read")
					return true
				}
				return false
			})
			var detail string
			ctx = model.WithProvisionalTool(ctx, func(id, name, target string) { detail = id + "/" + name + "/" + target })
			msg, err := readModelStreamContext(ctx, strings.NewReader(tc.wire), tc.protocol, "", func(string) {}, nil, nil)
			if (err != nil) != tc.interrupted || !reflect.DeepEqual(seen, []string{"read", "clear"}) {
				t.Fatalf("events %v err %v", seen, err)
			}
			if tc.protocol != "chat" && detail != "one/read_file/ok" {
				t.Fatal(detail)
			}
			if tc.interrupted && len(msg.Calls) != 0 || !tc.interrupted && (len(msg.Calls) != 1 || msg.Calls[0].Arguments != `{"path":"ok"}`) {
				t.Fatal(msg.Calls)
			}
		})
	}
}

func TestPreviewBoundAndInterleavedCompletion(t *testing.T) {
	var seen []string
	s := stream{preview: func(name, prefix string) bool {
		if len(prefix) > 16<<10 {
			t.Fatalf("preview received %d bytes", len(prefix))
		}
		seen = append(seen, name)
		return name != ""
	}}
	first := &callParts{name: "read_file", id: "one"}
	first.arguments.WriteString(strings.Repeat("a", 20<<10))
	second := &callParts{name: "grep_files"}
	second.arguments.WriteString(`{"pattern":"example"}`)
	s.previewCall(first)
	s.previewCall(first)
	s.previewCall(second)
	second.id = "two"
	s.previewCall(second)
	s.previewSnapshot(first, true)
	if s.activePreview != second {
		t.Fatal("older completion cleared newer preview")
	}
	s.previewSnapshot(second, true)
	s.clearPreview()
	if !reflect.DeepEqual(seen, []string{"read_file", "grep_files", ""}) {
		t.Fatal(seen)
	}
}
