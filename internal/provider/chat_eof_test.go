package provider

import (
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
func TestSSEFrameBoundaries(t *testing.T) {
	wire := "\ufeff: heartbeat\revent: message\r\ndata: one\rdata:  two \n\ndata\n\n"
	reader := newEventReader(iotest.OneByteReader(strings.NewReader(wire)))
	for _, want := range []string{"one\n two ", ""} {
		got, err := reader.next()
		if err != nil || got != want {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	if _, err := reader.next(); err != io.EOF {
		t.Fatal(err)
	}
	tooManyComments := strings.Repeat(": heartbeat\n", maxEvent/12+1)
	if _, err := newEventReader(strings.NewReader(tooManyComments)).next(); err == nil || err == io.EOF {
		t.Fatal("comments exceeded frame budget", err)
	}
	// Neither completed protocol should wait for a subsequent read.
	ended := io.MultiReader(strings.NewReader(events(chatStop, "[DONE]")), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err := readStream(ended, false, nil); err != nil {
		t.Fatal(err)
	}
}
