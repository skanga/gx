package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

type compactionExchange func(*http.Request) (*http.Response, error)

func (f compactionExchange) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGatewayCompactPrefix(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct{ name, frames, field, opaque string }{
		{"openai/gpt-6.1-sol", events(
			`{"type":"custom","kind":"openai.compaction","providerMetadata":{"openai":{"itemId":"cmp_1","encryptedContent":"sealed"}}}`,
			`{"type":"finish","finishReason":{"unified":"stop"}}`), "compactionTrigger", "sealed"},
		{"anthropic/claude-fable-5.2", events(
			`{"type":"text-start","id":"0","providerMetadata":{"anthropic":{"type":"compaction","signature":"signed"}}}`,
			`{"type":"text-delta","id":"0","delta":"Remember PLUM."}`, `{"type":"text-end","id":"0"}`,
			`{"type":"finish","finishReason":{"unified":"other","raw":"compaction"}}`), "compaction", "signed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := Client{Protocol: "gateway", Model: tc.name}
			client.HTTP = &http.Client{Transport: compactionExchange(func(req *http.Request) (*http.Response, error) {
				var body gatewayObject
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				vendor, _, _ := strings.Cut(tc.name, "/")
				opt := body.object("providerOptions").object(vendor)
				if string(opt["compactionTrigger"]) != "true" && opt.object("compaction").str("type") != "summarize" || opt[tc.field] == nil || !strings.Contains(string(body["prompt"]), "original") {
					t.Fatal(body)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.frames))}, nil
			})}
			reply, err := client.CompactPrefix(context.Background(), []model.Message{{Role: "user", Content: "original"}}, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(gatewayMessageParts(tc.name, reply))
			if !strings.Contains(string(raw), tc.opaque) {
				t.Fatal(string(raw))
			}
			raw, _ = json.Marshal(gatewayMessageParts("other", reply))
			if strings.Contains(string(raw), tc.opaque) {
				t.Fatal(string(raw))
			}
		})
	}
}

func TestGatewayCompactionRejectsOrdinaryAndMixedReplies(t *testing.T) {
	ctx := context.WithValue(context.Background(), gatewayCompactionKey{}, "anthropic")
	for _, frames := range [][]string{
		{`{"type":"text-delta","id":"0","delta":"ordinary summary"}`},
		{`{"type":"text-start","id":"0","providerMetadata":{"anthropic":{"type":"compaction","signature":""}}}`},
		{`{"type":"text-start","id":"0","providerMetadata":{"anthropic":{"type":"compaction","signature":"s"}}}`, `{"type":"text-start","id":"1"}`},
	} {
		frames = append(frames, `{"type":"finish","finishReason":{"unified":"other","raw":"compaction"}}`)
		if _, err := readGatewaySearchReply(ctx, strings.NewReader(events(frames...)), nil, "m", "", ""); err == nil {
			t.Fatal(frames)
		}
	}
}

func TestGatewayEffortUpdateRoutingAndLengthRetry(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct {
		name, levels, wish, want string
		lower, update            bool
	}{
		{"openai/gpt-6", "low medium high", "medium", "high", false, true},
		{"openai/gpt-6", "low medium high", "medium", "low", true, false},
		{"openai/gpt-6", "low high", "low", "high", true, true},
		{"openai/gpt-6", "high", "medium", "high", false, false},
		{"openai/gpt-6", "", "medium", "", false, false},
		{"openai/gpt-5.5", "low medium high", "medium", "medium", false, false},
		{"anthropic/claude-fable-5", "low medium high", "medium", "medium", false, false},
	} {
		t.Run(tc.name+"-"+tc.wish+tc.levels, func(t *testing.T) {
			client := Client{Protocol: "gateway", Model: tc.name, ReasoningEffort: func() string { return tc.wish }}
			client.capabilityCatalog.Store(&capabilityCatalog{connection: client.ConnectionID(), credential: client.catalogCredential(), models: map[string]Capabilities{tc.name: {Efforts: strings.Fields(tc.levels)}}})
			client.HTTP = &http.Client{Transport: compactionExchange(func(r *http.Request) (*http.Response, error) {
				var req gatewayObject
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					return nil, err
				}
				if got := req.str("reasoning"); got != tc.want || strings.Contains(string(req["prompt"]), "reasoningEffortUpdate") != tc.update {
					t.Fatalf("reasoning=%q prompt=%s", got, req["prompt"])
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(events(`{"type":"finish","finishReason":{"unified":"stop"}}`)))}, nil
			})}
			h := []model.Message{{Role: "user", Content: "old", TurnEffort: "high"}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "new", TurnEffort: tc.wish, EffortUpdate: tc.wish}}
			_, err := client.Turn((model.OutputRecovery{LowerEffort: tc.lower}).Context(context.Background()), h, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestModelSwitchAfterGatewayCheckpoint(t *testing.T) {
	const claude = "anthropic/claude-fable-5.2"
	const gpt = "openai/gpt-6.1-sol"
	root, repo := t.TempDir(), t.TempDir()
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s != nil {
			s.Close()
		}
	})
	appendMessage := func(m model.Message) {
		t.Helper()
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	reply := func(name, signature string) model.Message {
		return model.Message{Role: "assistant", Content: signature + " visible", Gateway: &model.GatewayReplay{Model: name, Parts: []json.RawMessage{json.RawMessage(`{"type":"reasoning","text":"SIG_` + signature + `"}`)}}}
	}
	appendMessage(model.Message{Role: "user", Content: "archive"})
	appendMessage(reply(claude, "archive"))
	appendMessage(model.Message{Role: "user", Content: "kept"})
	step := reply(claude, "tool")
	step.Calls = []model.Call{{ID: "call_1", Name: "read_file", Arguments: "{}"}}
	appendMessage(step)
	appendMessage(model.Message{Role: "tool", ToolCallID: "call_1", Content: "file contents"})
	appendMessage(reply(claude, "kept"))
	appendMessage(model.Message{Role: "user", Content: "same model"})
	appendMessage(reply(gpt, "same"))
	if err := s.SaveGatewayCheckpoint(0, 2, reply(gpt, "block")); err != nil {
		t.Fatal(err)
	}
	appendMessage(model.Message{Role: "user", Content: "later"})
	appendMessage(reply(claude, "later"))
	id := s.ID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = session.OpenID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	history := s.ContextMessages()
	fork, err := session.ForkID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	branch, err := session.OpenID(root, repo, fork.ForkID)
	if err != nil {
		t.Fatal(err)
	}
	defer branch.Close()
	if got := branch.ContextMessages(); !reflect.DeepEqual(got, history) {
		t.Fatal("fork changed the checkpoint or retained turns")
	}
	if s.NeedsReasoningRefold() || s.Messages()[3].Gateway == nil {
		t.Fatal("projection must preserve archived messages and use the provider checkpoint directly")
	}
	for _, name := range []string{claude, gpt} {
		c := Client{Protocol: "gateway"}
		body, err := c.buildRequest(name, "", "", history, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		prompt := body["prompt"].([]object)
		wire, err := json.Marshal(prompt)
		if err != nil {
			t.Fatal(err)
		}
		for _, wanted := range []string{"tool visible", "kept visible", "file contents", "read_file", "call_1"} {
			if !strings.Contains(string(wire), wanted) {
				t.Fatalf("missing %q in %s", wanted, wire)
			}
		}
		for _, hidden := range []string{"SIG_tool", "SIG_kept", "SIG_archive"} {
			if strings.Contains(string(wire), hidden) {
				t.Fatalf("found %q in %s", hidden, wire)
			}
		}
		if name == claude {
			if prompt[0]["role"] != "user" || !strings.Contains(prompt[0]["content"].([]any)[0].(object)["text"].(string), "<compacted_conversation>") || !strings.Contains(string(wire), "SIG_later") || strings.Contains(string(wire), "SIG_block") {
				t.Fatal(string(wire))
			}
		} else if prompt[0]["role"] != "assistant" || !strings.Contains(string(wire), "SIG_block") || !strings.Contains(string(wire), "SIG_same") || strings.Contains(string(wire), "SIG_later") {
			t.Fatal(string(wire))
		}
	}
}
