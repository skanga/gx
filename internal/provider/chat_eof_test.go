package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestChatCleanEOFAfterFinish(t *testing.T) {
	const text = `{"choices":[{"delta":{"content":"hello"}}]}`
	const usage = `{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1}}`
	for _, suffix := range []string{"", events(usage), "data: " + usage, "data: [DONE]", "data: [DONE]\n", "data: {truncated"} {
		for _, newline := range []string{"\n", "\r\n", "\r"} {
			wire := strings.ReplaceAll("\ufeff"+events(text, chatStop)+suffix, "\n", newline)
			msg, err := readStream(iotest.OneByteReader(strings.NewReader(wire)), false, nil)
			if err != nil || msg.Content != "hello" {
				t.Fatalf("suffix %q, newline %q: %q, %v", suffix, newline, msg.Content, err)
			}
		}
	}
	for _, suffix := range []string{"", "data: [DONE]", "data: " + chatStop, "data: " + chatStop + "\n"} {
		if _, err := readStream(strings.NewReader(events(text)+suffix), false, nil); !errors.Is(err, errIncomplete) {
			t.Fatalf("unfinished %q: %v", suffix, err)
		}
	}
	const call = `{"choices":[{"delta":{"tool_calls":[{"id":"one","function":{"name":"read","arguments":"{}"}}]}}]}`
	msg, err := readStream(strings.NewReader(events(call, chatTools)), false, nil)
	if err != nil || len(msg.Calls) != 1 {
		t.Fatal(msg, err)
	}
	if _, err = readStream(strings.NewReader(events(call, chatStop)), false, nil); err == nil {
		t.Fatal("accepted a stop with unfinished calls")
	}
	broken := io.MultiReader(strings.NewReader(events(call, chatTools)), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err = readStream(broken, false, nil); err == nil {
		t.Fatal("transport failure counted as clean EOF")
	}
}

func TestChatUsageTrailerValidation(t *testing.T) {
	const seed = `{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`
	for _, bad := range []string{
		`{}`, `{"choices":[]}`, `{"choices":[{"index":1,"delta":{}}],"usage":{}}`,
		`{"choices":[{"delta":{"role":"user"}}],"usage":{}}`,
		`{"choices":[{"delta":{"reasoning":"late"}}],"usage":{}}`,
		`{"choices":[{"delta":{"function_call":{"name":"unexpected"}}}],"usage":{}}`,
		`{"choices":[],"usage":{"prompt_tokens":-1}}`, `{"choices":[],"usage":{"prompt_tokens":1.5}}`,
		`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":5}}`,
		`{"choices":[],"usage":{"prompt_tokens":5}}`,
	} {
		if _, err := readStream(strings.NewReader(events(chatStop, seed, bad)), false, nil); err == nil {
			t.Fatalf("accepted invalid trailer %s", bad)
		}
	}
}

// Combined fixture from "chat completions accepts every benign stream variant in one reply".
func TestChatEmptyLegacyCallAndUsageAtEOF(t *testing.T) {
	wire := events(
		`{"model":"","choices":[{"delta":{"role":"assistant","content":""}}]}`,
		`{"choices":[{"delta":{"content":"hello"}}]}`,
		`{"model":"","choices":[{"delta":{"role":"assistant","function_call":{"name":"","arguments":""}},"finish_reason":"stop"}]}`,
		`{"choices":[{"delta":{}}],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":17}}`,
	)
	msg, err := readStream(strings.NewReader(wire), false, nil)
	if err != nil || msg.Content != "hello" {
		t.Fatal(msg, err)
	}
}

// Port of fx's "provider framing bounds lines assembled events and ignored wire".
func TestSSEFramingLimits(t *testing.T) {
	for _, tc := range []struct {
		wire  string
		limit int
		want  string
		code  StreamDecodeError
	}{
		{"data: 12\n\n", 8, "12", ""},
		{"data: 12\n\n", 7, "", "ResponsesEventTooLarge"},
		{"data:12\ndata:34\ndata:56\n\n", 8, "12\n34\n56", ""},
		{"data:12\ndata:34\ndata:56\n\n", 7, "", "ResponsesEventTooLarge"},
	} {
		r := newEventReader(iotest.OneByteReader(strings.NewReader(tc.wire)), "openai-responses")
		r.eventLimit = tc.limit
		got, err := r.next()
		if got != tc.want || (tc.code == "" && err != nil) || (tc.code != "" && err != tc.code) {
			t.Fatal(tc, got, err)
		}
	}
	const wire = ": ignored\r\nevent: message\r\ndata:x\r\n\r\n"
	for _, limit := range []int{len(wire), len(wire) - 2} {
		r := newEventReader(strings.NewReader(wire), "grok")
		r.streamLimit = limit
		got, err := r.next()
		if limit == len(wire) {
			if got != "x" || err != nil {
				t.Fatal(got, err)
			}
			if _, err = r.next(); err != io.EOF {
				t.Fatal(err)
			}
		} else if err != StreamDecodeError("XaiGrokResourceLimitExceeded") {
			t.Fatal(err)
		}
	}
}

func TestSSEFrameBoundaries(t *testing.T) {
	wire := "\ufeff: heartbeat\revent: message\r\ndata: one\rdata:  two \n\ndata\n\n"
	reader := newEventReader(iotest.OneByteReader(strings.NewReader(wire)), "chat")
	for _, want := range []string{"one\n two ", ""} {
		got, err := reader.next()
		if err != nil || got != want {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	if _, err := reader.next(); err != io.EOF {
		t.Fatal(err)
	}
	tooManyComments := strings.Repeat(": heartbeat\n", (1<<20)/12+1)
	if _, err := newEventReader(strings.NewReader(tooManyComments), "chat").next(); err == nil || err == io.EOF {
		t.Fatal("comments exceeded frame budget", err)
	}
	// Neither completed protocol should wait for a subsequent read.
	ended := io.MultiReader(strings.NewReader(events(chatStop, "[DONE]")), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err := readStream(ended, false, nil); err != nil {
		t.Fatal(err)
	}
}

func TestChatResponseIdentity(t *testing.T) {
	const content = `"choices":[{"index":0,"delta":{"content":"x"}}]`
	const trailer = `"choices":[],"usage":{}`
	for _, tc := range []struct {
		first, last string
		valid       bool
	}{
		{`"id":"a","model":"served"`, `"id":"a","model":"served"`, true},
		{`"id":null,"model":""`, `"id":"a","model":"served"`, true},
		{`"id":"a","model":"served"`, `"id":null,"model":""`, true},
		{`"id":"a","model":"served"`, `"id":"b"`, false},
		{`"id":"a","model":"served"`, `"model":"Served"`, false},
		{`"id":"a"`, `"id":""`, false},
		{`"id":false`, `"id":null`, false},
		{`"model":7`, `"model":null`, false},
		{`"id":"` + strings.Repeat("é", 128) + `"`, `"model":"` + strings.Repeat("é", 512) + `"`, true},
		{`"id":"` + strings.Repeat("é", 128) + `x"`, `"model":null`, false},
		{`"id":"a"`, `"model":"` + strings.Repeat("é", 512) + `x"`, false},
	} {
		wire := events("{"+tc.first+","+content+"}", chatStop, "{"+tc.last+","+trailer+"}", "[DONE]")
		reply, err := readStream(strings.NewReader(wire), false, nil)
		if tc.valid && (err != nil || reply.Content != "x") || !tc.valid && (!errors.Is(err, errInvalid) || reply.Content != "") {
			t.Fatalf("first %q last %q: %+v %v", tc.first, tc.last, reply, err)
		}
	}
}

func TestChatServedModel(t *testing.T) {
	for _, tc := range []struct{ requested, served, want string }{
		{"gpt-4o", "GPT-4O", ""}, {"gpt-4o", "GPT-4O-2024-08-06", ""}, {"gpt-4o", "gpt-4o--", "gpt-4o--"},
		{strings.Repeat("m", 300), strings.Repeat("m", 300), ""}, {"m", "llama\x1b[2J\n\u202e", `llama\x1b[2J\x0a\u{202e}`},
		{"m", strings.Repeat("x", 252) + "💡y", strings.Repeat("x", 252) + "..."},
	} {
		raw, err := json.Marshal(map[string]any{"model": tc.served, "id": "a\n", "choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": "ok"}, "finish_reason": "stop"}}})
		if err != nil {
			t.Fatal(err)
		}
		reply, err := readModelStream(strings.NewReader(events(string(raw))), "chat", tc.requested, nil, nil, nil, nil)
		if err != nil || reply.ServedModel != tc.want || reply.GenerationID != `a\x0a` {
			t.Fatal(reply, err)
		}
	}
}

func TestServedIdentityFromProtocolSnapshots(t *testing.T) {
	response := events(`{"type":"response.created","response":{"model":"provisional"}}`, `{"type":"response.completed","response":{"status":"completed","id":"finished","model":"llama3","output":[]}}`)
	reply, err := readModelStream(strings.NewReader(response), "codex", "alias", nil, nil, nil, nil)
	if err != nil || reply.RequestedModel != "alias" || reply.ServedModel != "llama3" || reply.GenerationID != "finished" {
		t.Fatal(reply, err)
	}
	reply, err = readAnthropicReply(strings.NewReader(anthropicFixture(t, "text")), nil, true, nil, "alias", context.Background(), nil, nil)
	if err != nil || reply.RequestedModel != "alias" || reply.ServedModel != "qwen2.5:0.5b" || reply.GenerationID != "msg_a4216e0d39afa02d74232fc3" {
		t.Fatal(reply, err)
	}
}
