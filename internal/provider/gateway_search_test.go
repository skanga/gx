package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gx/internal/debugtrace"
	"gx/internal/model"
)

func TestGatewaySearchReplay(t *testing.T) {
	frames := []string{
		`{"type":"reasoning-start","id":"r"}`,
		`{"type":"reasoning-delta","id":"r","delta":"inspect"}`,
		`{"type":"reasoning-end","id":"r","providerMetadata":{"anthropic":{"signature":"signed"}}}`,
		`{"type":"text-delta","delta":"Before"}`,
		`{"type":"tool-call","toolName":"exa_search","toolCallId":"s","input":{"query":"terms"}}`,
		`{"type":"tool-result","toolCallId":"s","result":{"results":[]}}`,
		`{"type":"text-delta","delta":"After"}`,
		`{"type":"finish","finishReason":{"unified":"stop"}}`,
	}
	msg, err := readGatewaySearchReply(context.Background(), strings.NewReader("data: "+strings.Join(frames, "\n\ndata: ")+"\n\n"), nil, "m", "exa_search", "")
	if err != nil || msg.Gateway == nil || msg.Gateway.Continue || msg.Content != "BeforeAfter" {
		t.Fatal(msg, err)
	}
	saved, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var restored model.Message
	if err = json.Unmarshal(saved, &restored); err != nil {
		t.Fatal(err)
	}
	prompt, err := json.Marshal(gatewayBody("m", []model.Message{restored}, nil, nil, true)["prompt"])
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Content []struct {
			Type, Text      string
			ProviderOptions struct{ Anthropic struct{ Signature string } }
			Output          struct{ Value struct{ Results []string } }
		}
	}
	if err = json.Unmarshal(prompt, &rows); err != nil || len(rows) != 1 || len(rows[0].Content) != 5 {
		t.Fatalf("invalid replay %s: %v", prompt, err)
	}
	p := rows[0].Content
	if p[0].ProviderOptions.Anthropic.Signature != "signed" || p[1].Text != "Before" || p[2].Type != "tool-call" || p[3].Output.Value.Results == nil || p[4].Text != "After" {
		t.Fatalf("unexpected replay %s", prompt)
	}
}

func TestGatewayToolAdmission(t *testing.T) {
	const search = `{"type":"tool-call","toolName":"exa_search","toolCallId":"s","input":{"query":"tea"}}`
	const local = `{"type":"tool-call","toolName":"read_file","toolCallId":"r","input":{"path":"x"}}`
	const partial = `{"type":"tool-result","toolCallId":"s","preliminary":true,"result":{"partial":true}}`
	const final = `{"type":"tool-result","toolCallId":"s","result":{"results":[]}}`
	const finish = `{"type":"finish","finishReason":{"unified":"tool-calls"}}`
	const invalidResult = "MalformedProviderResultIdentity"
	const invalidID = "MalformedAuthoritativeToolIdentity"
	for _, tc := range []struct {
		name   string
		frames []string
		want   string
	}{
		{"preliminary then final", []string{search, partial, final}, ""},
		{"preliminary only", []string{search, partial}, invalidResult},
		{"preliminary after final", []string{search, final, partial}, invalidResult},
		{"unsolicited result", []string{final}, invalidResult},
		{"result before call", []string{final, search}, invalidResult},
		{"null result", []string{search, `{"type":"tool-result","toolCallId":"s","result":null}`}, invalidResult},
		{"invalid preliminary", []string{search, `{"type":"tool-result","toolCallId":"s","preliminary":null,"result":{}}`}, invalidResult},
		{"ambiguous result", []string{search, search, final}, invalidResult},
		{"null execution flag", []string{strings.Replace(search, `"input"`, `"providerExecuted":null,"input"`, 1)}, invalidResult},
		{"local result", []string{local, `{"type":"tool-result","toolCallId":"r","result":{}}`}, invalidResult},
		{"explicitly local", []string{strings.Replace(search, `"input"`, `"providerExecuted":false,"input"`, 1), final}, invalidResult},
		{"unknown local ID", []string{strings.Replace(local, `"r"`, "null", 1)}, invalidID},
		{"non-string result ID", []string{search, strings.Replace(final, `"s"`, "7", 1)}, invalidResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := readGatewaySearchReply(context.Background(), strings.NewReader(events(append(tc.frames, finish)...)), nil, "m", "exa_search", "")
			if tc.want != "" {
				if err == nil || err.Error() != tc.want || len(msg.Calls) > 0 || msg.Gateway != nil {
					t.Fatalf("reply %+v, error %v", msg, err)
				}
				return
			}
			raw, _ := json.Marshal(msg.Gateway)
			if err != nil || msg.Gateway == nil || !strings.Contains(string(raw), "results") || strings.Contains(string(raw), "partial") {
				t.Fatalf("replayed %s, error %v", raw, err)
			}
		})
	}
}

func TestGatewayMessageReplay(t *testing.T) {
	frames := []string{
		`{"type":"text-start","id":"A","providerMetadata":{"openai":{"itemId":"A","phase":"commentary"}}}`,
		`{"type":"text-delta","id":"A","delta":"Looking."}`,
		`{"type":"text-end","id":"A"}`,
		`{"type":"reasoning-start","id":"r","providerMetadata":{"anthropic":{"id":"opaque","signature":"partial"}}}`,
		`{"type":"reasoning-delta","id":"r","delta":"hidden"}`,
		`{"type":"reasoning-end","id":"r","providerMetadata":{"anthropic":{"signature":"before"}}}`,
		`{"type":"text-start","id":"E","providerMetadata":{"openai":{"itemId":"E"}}}`,
		`{"type":"text-end","id":"E"}`,
		`{"type":"reasoning-start","id":"r"}`,
		`{"type":"reasoning-end","id":"r","providerMetadata":{"anthropic":{"signature":"after"}}}`,
		`{"type":"text-start","id":"A","providerMetadata":{"openai":{"itemId":"B","phase":"final_answer"}}}`,
		`{"type":"text-delta","id":"A","delta":"Found."}`,
		`{"type":"text-end","id":"A"}`,
		`{"type":"finish","finishReason":{"unified":"stop"}}`,
	}
	var shown strings.Builder
	msg, err := readGatewayReply(strings.NewReader(events(frames...)), func(s string) { shown.WriteString(s) }, "m")
	if err != nil || msg.Content != "Looking.\n\nFound." || shown.String() != msg.Content || msg.Gateway == nil || len(msg.Gateway.Parts) != 5 {
		t.Fatal(msg, err)
	}
	for i, want := range []string{`"text":"Looking."`, `"id":"opaque","signature":"before"`, `"itemId":"E"`, `"signature":"after"`, `"text":"Found."`} {
		if !strings.Contains(string(msg.Gateway.Parts[i]), want) {
			t.Fatal(string(msg.Gateway.Parts[i]))
		}
	}
	saved, _ := json.Marshal(msg)
	var restored model.Message
	if err = json.Unmarshal(saved, &restored); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"m", "different"} {
		wire, _ := json.Marshal(gatewayBody(name, []model.Message{restored}, nil, nil, true))
		if strings.Contains(string(wire), "opaque") != (name == "m") || !strings.Contains(string(wire), "Found.") {
			t.Fatal(string(wire))
		}
	}
	for _, kind := range []string{"reasoning", "text"} {
		wire := events(`{"type":"`+kind+`-start","id":"s"}`, `{"type":"`+kind+`-end","id":"s"}`, `{"type":"`+kind+`-delta","id":"s","delta":""}`)
		_, err := readGatewayReply(strings.NewReader(wire), nil, "m")
		if err != errGatewayState {
			t.Fatal(err)
		}
	}
}

func TestGatewayReplaysCompactionAndToolSignatures(t *testing.T) {
	frames := []string{
		`{"type":"custom","kind":"anthropic.message_start","providerMetadata":{"anthropic":{"id":"ignored"}}}`,
		`{"type":"custom","kind":"openai.compaction","providerMetadata":{"openai":{"itemId":"cmp","encryptedContent":"opaque"}}}`,
		`{"type":"tool-input-start","id":"not:portable","toolName":"read_file","providerMetadata":{"vertex":{"thoughtSignature":"signed","phase":"old"}}}`,
		`{"type":"text-delta","delta":"Reading."}`,
		`{"type":"tool-input-delta","id":"not:portable","delta":"{}","providerMetadata":{"vertex":{"deltaField":"delta-tag"}}}`,
		`{"type":"tool-input-end","id":"not:portable","providerMetadata":{"vertex":{"endField":"end-tag"}}}`,
		`{"type":"tool-call","toolCallId":"not:portable","toolName":"read_file","input":{"path":"one"},"providerMetadata":{"vertex":{"phase":"new"}}}`,
		`{"type":"finish","finishReason":{"unified":"tool-calls"}}`,
	}
	msg, err := readGatewayReply(strings.NewReader(events(frames...)), nil, "m")
	if err != nil || len(msg.Calls) != 1 || msg.Gateway == nil {
		t.Fatal(msg, err)
	}
	msg.Calls[0].ID = "gx_call_1"
	for _, name := range []string{"m", "different"} {
		parts := gatewayMessageParts(name, msg)
		encoded, err := json.Marshal(parts)
		wire := string(encoded)
		if err != nil || strings.Count(wire, "gx_call_1") != 1 || strings.Contains(wire, "not:portable") || strings.Contains(wire, "gx-local-call") || strings.Contains(wire, "ignored") {
			t.Fatal(wire, err)
		}
		if name == "m" {
			if len(parts) != 3 || !strings.Contains(wire, "opaque") || !strings.Contains(wire, "signed") || strings.Index(wire, "gx_call_1") > strings.Index(wire, "Reading.") {
				t.Fatal(wire)
			}
			for _, field := range []string{"delta-tag", "end-tag", `"phase":"new"`} {
				if !strings.Contains(wire, field) {
					t.Fatal(wire)
				}
			}
		} else if len(parts) != 2 || strings.Contains(wire, "opaque") || strings.Contains(wire, "signed") {
			t.Fatal(wire)
		}
	}
}

func TestGatewayOrphanToolInputSignature(t *testing.T) {
	wire := events(`{"type":"tool-input-end","id":"missing","providerMetadata":{"vertex":{"thoughtSignature":"private"}}}`,
		`{"type":"finish","finishReason":{"unified":"stop"}}`)
	if _, err := readGatewayReply(strings.NewReader(wire), nil, "m"); err != errGatewayState {
		t.Fatal(err)
	}
}

func TestGatewayRepeatedCallReplay(t *testing.T) {
	var frames []string
	for _, path := range []string{"a", "b", "c"} {
		frames = append(frames,
			`{"type":"tool-input-start","id":"same","toolName":"read_file","providerMetadata":{"vertex":{"thoughtSignature":"sig-`+path+`"}}}`,
			`{"type":"tool-input-delta","id":"same","delta":"{\"path\":\"`+path+`\"}"}`,
			`{"type":"tool-input-end","id":"same"}`,
			`{"type":"tool-call","toolCallId":"same","toolName":"read_file"}`)
	}
	frames = append(frames, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`)
	msg, err := readGatewayReply(strings.NewReader(events(frames...)), nil, "m")
	if err != nil || len(msg.Calls) != 3 {
		t.Fatal(msg, err)
	}
	parts := gatewayMessageParts("m", msg)
	if len(parts) != len(msg.Calls) {
		t.Fatal(parts)
	}
	for i, id := range []string{"same", "gx_call_1", "gx_call_2"} {
		path := []string{"a", "b", "c"}[i]
		call := msg.Calls[i]
		part, _ := json.Marshal(parts[i])
		if call.ID != id || call.Arguments != `{"path":"`+path+`"}` || !strings.Contains(string(part), `"thoughtSignature":"sig-`+path+`"`) || !strings.Contains(string(part), `"toolCallId":"`+id+`"`) {
			t.Fatalf("call %d: %+v; part %s", i, call, part)
		}
	}
}

func TestGatewayAssignsMissingAndUnusableLocalIDs(t *testing.T) {
	frames := []string{`{"type":"tool-call","toolName":"read_file","input":{}}`}
	for _, id := range []string{"", "  ", strings.Repeat("x", maxToolIDBytes+1)} {
		frames = append(frames, `{"type":"tool-call","toolName":"read_file","input":{},"toolCallId":"`+id+`"}`)
	}
	frames = append(frames, `{"type":"tool-input-start","toolName":"read_file"}`, `{"type":"tool-input-delta","delta":"{}"}`, `{"type":"tool-input-end"}`, `{"type":"tool-call"}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`)
	msg, err := readGatewayReply(strings.NewReader(events(frames...)), nil, "m")
	if err != nil || len(msg.Calls) != 5 {
		t.Fatal(msg, err)
	}
	for i, id := range []string{"gx_call_1", "gx_call_2", "gx_call_3", "gx_call_4", "gx_call_5"} {
		if call := msg.Calls[i]; call.ID != id || call.ArgumentError != "" {
			t.Fatal(call)
		}
	}
}

func TestGatewayReconcilesProvisionalCallsByArguments(t *testing.T) {
	frames := []string{
		`{"type":"tool-input-start","id":"p1","toolName":"read_file","providerMetadata":{"vertex":{"thoughtSignature":"first"}}}`,
		`{"type":"tool-input-delta","id":"p1","delta":"{\"path\":\"a\",\"line\":2}"}`,
		`{"type":"tool-input-end","id":"p1"}`,
		`{"type":"tool-input-start","id":"p2","toolName":"read_file","providerMetadata":{"vertex":{"thoughtSignature":"second"}}}`,
		`{"type":"tool-input-delta","id":"p2","delta":"{\"line\":4,\"path\":\"b\"}"}`,
		`{"type":"tool-input-end","id":"p2"}`,
		`{"type":"tool-call","toolCallId":"final_b","toolName":"read_file","input":{"path":"b","line":4}}`,
		`{"type":"tool-call","toolCallId":"final_a","toolName":"read_file","input":{"line":2,"path":"a"},"providerMetadata":{"vertex":{"final":true}}}`,
		`{"type":"finish","finishReason":{"unified":"tool-calls"}}`,
	}
	msg, err := readGatewayReply(strings.NewReader(events(frames...)), nil, "m")
	if err != nil || len(msg.Calls) != 2 || msg.Calls[0].ID != "final_b" || msg.Calls[1].ID != "final_a" {
		t.Fatal(msg, err)
	}
	parts := gatewayMessageParts("m", msg)
	if len(parts) != 2 {
		t.Fatal(parts)
	}
	for i, id := range []string{"final_a", "final_b"} {
		raw, _ := json.Marshal(parts[i])
		sig := []string{"first", "second"}[i]
		if !strings.Contains(string(raw), `"toolCallId":"`+id+`"`) || !strings.Contains(string(raw), `"thoughtSignature":"`+sig+`"`) || i == 0 && !strings.Contains(string(raw), `"final":true`) {
			t.Fatal(string(raw))
		}
	}
	frames[6] = strings.Replace(frames[6], `"line":4`, `"line":4.0`, 1)
	if _, err := readGatewayReply(strings.NewReader(events(frames...)), nil, "m"); err != errGatewayState {
		t.Fatal(err)
	}
}

func TestGatewayConflictingFinalName(t *testing.T) {
	for _, name := range []string{`"write_file"`, `""`, `null`} {
		wire := events(`{"type":"tool-input-start","id":"p","toolName":"read_file"}`,
			`{"type":"tool-call","toolCallId":"p","toolName":`+name+`,"input":{"path":"a"}}`,
			`{"type":"finish","finishReason":{"unified":"tool-calls"}}`)
		if msg, err := readGatewayReply(strings.NewReader(wire), nil, "m"); err == nil || len(msg.Calls) != 0 {
			t.Fatal(msg, err)
		}
	}
}

func TestGatewayRestoresEarlierIDOncePerReply(t *testing.T) {
	history := []model.Message{
		{Role: "assistant", Calls: []model.Call{{ID: "dup", Name: "subagent", Arguments: `{"agent":"a","message":"go"}`}}},
		{Role: "tool", ToolCallID: "dup", Content: "sent"},
	}
	frames := []string{
		`{"type":"tool-call","toolCallId":"dup","toolName":"subagent","input":{"agent":"a","message":"different"}}`,
		`{"type":"tool-input-start","id":"dup","toolName":"subagent","providerMetadata":{"vertex":{"thoughtSignature":"one"}}}`,
		`{"type":"tool-input-delta","id":"dup","delta":"{\"request\":{\"message\":\"go\",\"agent\":\"a\"}}"}`,
		`{"type":"tool-input-end","id":"dup"}`,
		`{"type":"tool-call","toolCallId":"dup","toolName":"subagent"}`,
		`{"type":"tool-call","toolCallId":"dup","toolName":"subagent","input":{"agent":"a","message":"go"},"providerMetadata":{"vertex":{"thoughtSignature":"two"}}}`,
		`{"type":"finish","finishReason":{"unified":"tool-calls"}}`,
	}
	msg, err := readGatewaySearchReply(context.Background(), strings.NewReader(events(frames...)), nil, "m", "", "", history...)
	if err != nil || len(msg.Calls) != 3 {
		t.Fatal(msg, err)
	}
	parts := gatewayMessageParts("m", msg)
	if len(parts) != 3 {
		t.Fatal(parts)
	}
	for i, want := range []string{"gx_call_1", "dup", "gx_call_3"} {
		call := msg.Calls[i]
		part, _ := json.Marshal(parts[i])
		if !strings.Contains(string(part), `"toolCallId":"`+want+`"`) || (i == 1) != (call.GatewayRepeatOf == "dup") {
			t.Fatal(call, string(part))
		}
	}
}

func TestGatewayCutPreservesFinishedCalls(t *testing.T) {
	const start = `{"type":"tool-input-start","id":"done","toolName":"read_file"}`
	const done = `{"type":"tool-call","toolCallId":"done","toolName":"read_file","input":{"path":"one"},"providerMetadata":{"vertex":{"thoughtSignature":"sig-done"}}}`
	const truncated = `{"type":"tool-input-start","id":"cut","toolName":"read_file"}`
	const delta = `{"type":"tool-input-delta","id":"cut","delta":"{\"path\":\"two"}`
	const reasoning = `{"type":"reasoning-start","id":"r","providerMetadata":{"vertex":{"thoughtSignature":"sig-open"}}}`
	for _, open := range []bool{false, true} {
		frames := []string{start, done, truncated, delta}
		if open {
			frames = append(frames, reasoning)
		}
		frames = append(frames, `{"type":"finish","finishReason":{"unified":"length","raw":"MAX_TOKENS"}}`)
		msg, err := readGatewayReply(strings.NewReader(events(frames...)), nil, "m")
		if err != model.ErrOutputLimit || msg.OutputCut == nil || msg.OutputCut.Skipped != 1 || len(msg.Calls) != 1 || msg.Calls[0].ID != "done" {
			t.Fatal(msg, err)
		}
		wire, _ := json.Marshal(gatewayMessageParts("m", msg))
		if open && msg.Gateway != nil || !open && !strings.Contains(string(wire), "sig-done") || strings.Contains(string(wire), "sig-open") {
			t.Fatal(string(wire))
		}
	}
}

func TestGatewayRecoveryKeepsNovelResultsAndSignatures(t *testing.T) {
	frames := []string{
		`{"type":"reasoning-start","id":"r"}`,
		`{"type":"reasoning-end","id":"r","providerMetadata":{"anthropic":{"signature":"reasoning-signature"}}}`,
		`{"type":"text-delta","delta":"discarded draft"}`,
		`{"type":"tool-call","toolName":"exa_search","toolCallId":"old","input":{"query":"previous"}}`,
		`{"type":"tool-call","toolName":"exa_search","toolCallId":"new","input":{"query":"current"},"providerMetadata":{"vertex":{"thoughtSignature":"call-signature"}}}`,
		`{"type":"tool-result","toolCallId":"new","result":{"answer":123}}`,
		`{"type":"tool-result","toolCallId":"old","result":{"answer":"repeated answer"}}`,
		`{"type":"finish","finishReason":{"unified":"error","raw":"provider_error"}}`,
	}
	ctx := WithRecoveredToolIDs(context.Background(), map[string]bool{"old": true})
	_, err := readGatewaySearchReply(ctx, strings.NewReader(events(frames...)), nil, "native", "exa_search", "")
	var failure *GatewayStreamFailure
	if !errors.As(err, &failure) || failure.ToolRecovery != model.ContinueConfirmedTool || failure.Confirmed == nil {
		t.Fatalf("missing confirmed result: %v", err)
	}
	m := model.Message{Role: "assistant", Gateway: failure.Confirmed}
	history := m.RecoveredGatewayMessages()
	if len(history) != 2 || len(history[0].Calls) != 1 || history[0].Calls[0].ID != "new" || history[1].ToolCallID != "new" || history[1].Content != `{"answer":123}` {
		t.Fatalf("unexpected evidence %+v", history)
	}
	for _, name := range []string{"native", "different"} {
		prompt, _ := json.Marshal(gatewayBody(name, history, nil, nil, true)["prompt"])
		wire := string(prompt)
		if strings.Contains(wire, "discarded draft") || strings.Contains(wire, "repeated answer") ||
			!strings.Contains(wire, "current") || !strings.Contains(wire, `"role":"tool"`) ||
			strings.Contains(wire, "reasoning-signature") != (name == "native") || strings.Contains(wire, "call-signature") != (name == "native") {
			t.Fatalf("unexpected replay on %s: %s", name, wire)
		}
	}
}

func TestGatewayCutAfterHostedSearch(t *testing.T) {
	wire := events(
		`{"type":"tool-call","toolName":"exa_search","toolCallId":"s","input":{"query":"terms"}}`,
		`{"type":"tool-result","toolCallId":"s","result":{"results":[]}}`,
		`{"type":"finish","finishReason":{"unified":"length"}}`)
	msg, err := readGatewaySearchReply(context.Background(), strings.NewReader(wire), nil, "m", "exa_search", "")
	if !errors.Is(err, model.ErrOutputLimit) || msg.OutputCut == nil || !msg.OutputCut.ProviderExecuted {
		t.Fatal(msg, err)
	}
}

func TestGatewayCutRequiresLaterStart(t *testing.T) {
	const first = `{"type":"tool-input-start","id":"a","toolName":"read_file"}`
	const second = `{"type":"tool-input-start","id":"b","toolName":"write_file"}`
	const read = `{"type":"tool-call","toolCallId":"a","toolName":"read_file","input":{"path":"a"},"providerMetadata":{"vertex":{"thoughtSignature":"keep-me"}}}`
	const write = `{"type":"tool-call","toolCallId":"b","toolName":"write_file","input":{"path":"b","content":"partial"},"providerMetadata":{"vertex":{"thoughtSignature":"drop-me"}}}`
	const invalid = `{"type":"tool-call","toolCallId":"a","toolName":"read_file","input":"{"}`
	const args = `{"type":"tool-input-delta","id":"temp","delta":"{\"path\":\"a\"}"}`
	const end = `{"type":"tool-input-end","id":"temp"}`
	temp := strings.Replace(first, `"a"`, `"temp"`, 1)
	const finish = `{"type":"finish","finishReason":{"unified":"length"}}`
	for _, tc := range []struct {
		name          string
		frames        []string
		kept, skipped int
		firstTool     string
	}{
		{"no observed start", []string{write}, 0, 1, "write_file"},
		{"valid final JSON", []string{second, write}, 0, 1, "write_file"},
		{"repeated provisional start", []string{second, second, write}, 0, 1, "write_file"},
		{"renamed provisional call", []string{temp, args, end, read, second}, 1, 1, "write_file"},
		{"incomplete second input", []string{first, read, second}, 1, 1, "write_file"},
		{"reversed completion order", []string{first, second, write, read}, 1, 1, "write_file"},
		{"bad earlier arguments", []string{first, invalid, second}, 0, 2, "read_file"},
		{"no start before later input", []string{read, second}, 0, 2, "read_file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := readGatewayReply(strings.NewReader(events(append(tc.frames, finish)...)), nil, "m")
			if !errors.Is(err, model.ErrOutputLimit) || msg.OutputCut == nil || len(msg.Calls) != tc.kept || msg.OutputCut.Skipped != tc.skipped || msg.OutputCut.FirstTool != tc.firstTool {
				t.Fatalf("calls %+v cut %+v err %v", msg.Calls, msg.OutputCut, err)
			}
			wire, _ := json.Marshal(gatewayMessageParts("m", msg))
			if strings.Contains(string(wire), "drop-me") || strings.Contains(string(wire), "keep-me") != (tc.kept == 1) || strings.Contains(string(wire), "write_file") {
				t.Fatal(string(wire))
			}
		})
	}
}

func TestMalformedGatewayFrameKeepsToolEvidence(t *testing.T) {
	for _, tc := range []struct {
		start, strategy string
		recovery        model.ToolRecovery
		hosted          bool
	}{
		{`{"type":"tool-input-start","id":"w","toolName":"write_file"}`, "regenerate_tool", model.RegenerateLocalTool, false},
		{`{"type":"tool-input-start","id":"s","toolName":"exa_search","providerExecuted":true}`, "repeat_read_only_tool", model.RepeatProviderSearch, true},
		{`{"type":"tool-input-start","id":"p","toolName":"remote_action","providerExecuted":true}`, "reconcile_tool", model.ReconcileProviderTool, true},
	} {
		var out strings.Builder
		ctx := debugtrace.WithContext(context.Background(), debugtrace.Trace{Out: &out})
		wire := events(tc.start, `{"type":"private-payload"`)
		msg, err := readGatewaySearchReply(ctx, strings.NewReader(wire), nil, "fixture", "", "")
		var failure *GatewayStreamFailure
		var retry *model.RetryFailure
		if !errors.As(err, &failure) || failure.ToolRecovery != tc.recovery || !errors.As(err, &retry) || retry.Cause != "unreadable" || len(msg.Calls) != 0 {
			t.Fatalf("%s: %v, %+v", tc.strategy, err, failure)
		}
		failure.Trace(ctx, "", 1, true)
		want := fmt.Sprintf("attempt=1 saw_content=false saw_tool_start=true saw_provider_tool_start=%t recovery=%s replay_safe=false retry=true", tc.hosted, tc.strategy)
		if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "private-payload") {
			t.Fatal(out.String())
		}
	}
}
