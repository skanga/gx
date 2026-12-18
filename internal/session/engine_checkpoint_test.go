package session

import (
	"bytes"
	"encoding/json"
	"strings"

	"gx/internal/model"
	"os"
	"reflect"
	"testing"
)

// The reference fixture was encoded by fx's runtime/checkpoint.zig from a
// completed user/assistant turn, with seven input tokens.
func TestRestoreFXEngineCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	msgs := s.Messages()
	if len(msgs) != 2 || msgs[0].Content != "hello" || msgs[1].Content != "world" {
		t.Fatalf("restored messages: %v", msgs)
	}
	encoded, err := s.EngineCheckpoint()
	requireOK(t, err)
	history, _, err := decodeEngineHistory(encoded)
	requireOK(t, err)
	if history.Usage.Input == nil || *history.Usage.Input != 7 {
		t.Fatal("lost recorded usage")
	}
	if s.RestoreEngineCheckpoint(data) == nil {
		t.Fatal("restored over an existing conversation")
	}
}

func TestCheckpointRecordsNativeFileOperations(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.Append(model.Message{Role: "user", Content: "fix the test"}))
	calls := []model.Call{
		{ID: "r", Name: "read_file", Arguments: `{"path":"sum.go"}`},
		{ID: "e", Name: "edit_file", Arguments: `{"path":"sum.go"}`},
	}
	for _, c := range calls {
		requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{c}}))
		requireOK(t, s.Start(c, "allowed"))
		if c.ID == "r" {
			requireOK(t, s.FinishRead(c.ID, "completed", "old content", true, nil))
		} else {
			requireOK(t, s.Finish(c.ID, "completed", "edited", nil))
		}
	}
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "fixed"}))
	detail, err := Inspect(root, repo, s.ID(), 0)
	requireOK(t, err)
	files := detail.History[0].Execution.Files
	if len(files) != 2 || !files[0].FullFileView || !files[0].Stale || files[1].CallID != "e" {
		t.Fatal(files)
	}
	data, err := s.EngineCheckpoint()
	requireOK(t, err)
	for i := 0; i < 2; i++ {
		other := NewEphemeral(repo)
		requireOK(t, other.RestoreEngineCheckpoint(data))
		saved := other.Messages()[0].FileEvidence
		if saved == nil || !reflect.DeepEqual(*saved, files) {
			t.Fatalf("file history after restore %d = %+v, want %+v", i+1, saved, files)
		}
		data, err = other.EngineCheckpoint()
		requireOK(t, err)
	}
}

// fx's encoder wrote this fixture after decoding a gx checkpoint with two
// parallel reads. It includes both a successful result and a failed result.
func TestRestoreFXToolCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-tools.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	msgs := s.Messages()
	if len(msgs) != 5 || len(msgs[1].Calls) != 2 || msgs[1].Content != "checking" || msgs[2].Content != "found" || !msgs[3].ToolFailed || msgs[3].ToolCallID != "b" || msgs[4].Content != "world" {
		t.Fatalf("restored tool batch: %+v", msgs)
	}
	if files := msgs[0].FileEvidence; files == nil || len(*files) != 0 {
		t.Fatalf("reference checkpoint recorded an empty file list, got %v", files)
	}
	ops := s.Operations()
	if len(ops) != 2 || ops[0].Status != "completed" || ops[1].Status != "error" || ops[1].Call.Arguments != `{"path":"b"}` || ops[1].Result != "missing" {
		t.Fatalf("restored tool records: %+v", ops)
	}
	exported, err := s.EngineCheckpoint()
	requireOK(t, err)
	other := NewEphemeral(t.TempDir())
	requireOK(t, other.RestoreEngineCheckpoint(exported))
	if !reflect.DeepEqual(other.Messages(), msgs) || !reflect.DeepEqual(other.Operations(), ops) {
		t.Fatal("tool history changed after a second restore")
	}
}

// fx decoded the edit and encoded this checkpoint with its before/after snapshots.
func TestCheckpointSavedEditReview(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-file-review.fxcp")
	requireOK(t, err)
	for i := 0; i < 2; i++ {
		root, repo := t.TempDir(), t.TempDir()
		s := newSession(t, root, repo)
		requireOK(t, s.RestoreEngineCheckpoint(data))
		if diff := s.Diff(); !strings.Contains(diff, "-broken\n+fixed\n") {
			t.Fatalf("restore %d: %q", i+1, diff)
		}
		detail, err := Inspect(root, repo, s.ID(), 0)
		requireOK(t, err)
		result := detail.History[0].Execution.Steps[1].Results[0]
		if result.ResultMetadata == nil || !bytes.Contains(result.Presentation, []byte(`"path":"sum.go"`)) {
			t.Fatal(result)
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
	}
}

func TestNativeEditReviewRoundTrip(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.Append(model.Message{Role: "user", Content: "fix"}))
	call := model.Call{ID: "edit", Name: "edit_file", Arguments: `{"path":"sum.go"}`}
	edit := model.Edit{Path: "sum.go", Before: "context\nbroken\n", After: "context\nfixed\n"}
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	requireOK(t, s.Start(call, "allowed"))
	requireOK(t, s.Finish(call.ID, "completed", "edited", &edit))
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "done"}))
	detail, err := Inspect(root, repo, s.ID(), 0)
	requireOK(t, err)
	review := detail.History[0].Execution.Steps[0].Results[0].Presentation
	data, err := s.EngineCheckpoint()
	requireOK(t, err)
	other := NewEphemeral(t.TempDir())
	requireOK(t, other.RestoreEngineCheckpoint(data))
	if got := other.Diff(); got != "sum.go\n context\n-broken\n+fixed\n" {
		t.Fatalf("restored diff = %q", got)
	}
	ops := other.Operations()
	if len(ops) != 1 || !bytes.Equal(ops[0].CheckpointFileReview, review) || !validCheckpointFileReview(review) {
		t.Fatal(ops)
	}
	var p nativeFileReview
	requireOK(t, json.Unmarshal(ops[0].CheckpointFileReview, &p))
	if p.Added != 1 || p.Removed != 1 || len(p.Preview) != 3 || *p.Preview[1].Old != 2 || *p.Preview[2].New != 2 {
		t.Fatal(p)
	}
}

func TestNativeEditPreviewElidesRowsAndEscapesControlBytes(t *testing.T) {
	edit := model.Edit{Path: "new.go", Created: true, After: "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\t\n"}
	op := Operation{Status: "completed", Edit: &edit}
	raw, err := op.fileReview()
	requireOK(t, err)
	var p nativeFileReview
	requireOK(t, json.Unmarshal(raw, &p))
	if !p.Truncated || p.Kind != "added" || p.Added != 8 || len(p.Preview) != 6 || len(p.Rows) != 8 {
		t.Fatal(p)
	}
	if p.Preview[3].Kind != "elision" || p.Preview[3].Text != "⋯ +3 omitted" || p.Preview[5].Text != `eight\x09` || p.Rows[7].Text != "eight\t" {
		t.Fatalf("preview = %+v, review = %+v", p.Preview, p.Rows)
	}
}

func TestRestoreFXReplayCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-replay.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	before := s.Messages()
	if before[1].Gateway == nil || before[1].Gateway.Model != "fixture" || !bytes.Contains(before[1].Gateway.Parts[0], []byte("fixture-signature")) ||
		before[4].Gemini == nil || before[4].Gemini.Thoughts[0].Signature != "fixture-signature" {
		t.Fatal("provider replay missing")
	}
	encoded, err := s.EngineCheckpoint()
	requireOK(t, err)
	other := NewEphemeral(t.TempDir())
	requireOK(t, other.RestoreEngineCheckpoint(encoded))
	if !reflect.DeepEqual(before, other.Messages()) {
		t.Fatal("provider replay changed on second restore")
	}
}

// fx decoded a gx Gateway checkpoint and encoded it again to make this fixture.
func TestRestoreFXHostedCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-hosted.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	msgs := s.Messages()
	if len(msgs) != 3 || !msgs[1].StandaloneResponse || len(msgs[1].Calls) != 0 || msgs[2].Content != "world" {
		t.Fatalf("unexpected restored messages: %+v", msgs)
	}
	parts := msgs[1].Gateway.Parts
	if len(parts) != 2 || !bytes.Contains(parts[0], []byte("fixture-signature")) || !bytes.Contains(parts[1], []byte("stored-provider-evidence")) {
		t.Fatalf("unexpected restored tool exchange: %s", parts)
	}
}

func TestFXCompactedCheckpointRetainsSummaryAndRecentTurn(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-compacted.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	for range 2 {
		context := s.ContextMessages()
		if len(context) != 3 || !strings.Contains(context[0].Content, "Earlier work selected the parser.") || context[1].Content != "keep this turn" || context[2].Content != "kept answer" {
			t.Fatalf("restored context: %+v", context)
		}
		encoded, err := s.EngineCheckpoint()
		requireOK(t, err)
		h, _, err := decodeEngineHistory(encoded)
		requireOK(t, err)
		if len(h.History) != 2 || h.History[0].Removed != 7 || h.History[0].Compactions != 3 {
			t.Fatal("lost original compaction counts")
		}
		s = NewEphemeral(t.TempDir())
		requireOK(t, s.RestoreEngineCheckpoint(encoded))
	}
}

func TestNativeCompactedCheckpointResume(t *testing.T) {
	for _, gateway := range []bool{false, true} {
		s := NewEphemeral(t.TempDir())
		for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "one"}, {Role: "user", Content: "second"}, {Role: "assistant", Content: "two"}} {
			requireOK(t, s.Append(m))
		}
		if gateway {
			requireOK(t, s.SaveGatewayCheckpoint(0, 2, model.Message{Content: "handoff", Gateway: &model.GatewayReplay{Model: "fixture", ReasoningAnchor: "high", Parts: []json.RawMessage{json.RawMessage(`{"type":"custom","kind":"openai.compaction","providerOptions":{"openai":{"itemId":"saved"}}}`)}}}))
		} else {
			requireOK(t, s.SaveCheckpoint(0, 2, "handoff", CompactionFollowUp{}, ""))
		}
		b, err := s.EngineCheckpoint()
		requireOK(t, err)
		dst := NewEphemeral(t.TempDir())
		requireOK(t, dst.RestoreEngineCheckpoint(b))
		view := dst.ContextMessages()
		if len(view) != 3 || view[1].Content != "second" || view[2].Content != "two" {
			t.Fatalf("retained turns: %+v", view)
		}
		if gateway {
			if view[0].Gateway == nil || view[0].Content != "" || view[0].Gateway.ReasoningAnchor != "high" || !strings.Contains(string(view[0].Gateway.Parts[0]), "saved") || !strings.Contains(view[0].ReplayFallback, "handoff") {
				t.Fatalf("lost provider summary: %+v", view[0])
			}
		} else if !strings.Contains(view[0].Content, "handoff") || strings.Contains(view[0].Content, "available with read_tool_result") {
			t.Fatalf("bad portable summary: %s", view[0].Content)
		}
	}
}

func TestCheckpointCompactionInsideCompletedToolTurn(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	for _, m := range []model.Message{
		{Role: "user", Content: "fix parser"},
		{Role: "assistant", Calls: []model.Call{{ID: "before", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "before", Content: "archived file bytes"},
		{Role: "assistant", Calls: []model.Call{{ID: "after", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "after", Content: "retained file bytes"},
		{Role: "assistant", Content: "fixed"},
	} {
		requireOK(t, s.Append(m))
	}
	requireOK(t, s.SaveCheckpoint(0, 3, "parser examined", CompactionFollowUp{}, ""))
	b, err := s.EngineCheckpoint()
	requireOK(t, err)
	dst := NewEphemeral(t.TempDir())
	requireOK(t, dst.RestoreEngineCheckpoint(b))
	h := dst.ContextMessages()
	if len(h) != 5 || h[1].Content != "fix parser" || len(h[2].Calls) != 1 || h[2].Calls[0].ID != "after" || h[3].Content != "retained file bytes" || h[4].Content != "fixed" {
		t.Fatalf("in-turn resume: %+v", h)
	}
	if bytes.Contains(b, []byte("archived file bytes")) {
		t.Error("checkpoint included archived tool output")
	}
}

func TestFXRuntimeContextCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v4-runtime.fxcp")
	requireOK(t, err)
	for range 2 {
		s := NewEphemeral(t.TempDir())
		requireOK(t, s.RestoreEngineCheckpoint(data))
		base, latest := runtimeHistory(s.state)
		if base != "initial branch\n\ninitial mode" || latest != "updated branch" {
			t.Fatalf("runtime history = %q, %q", base, latest)
		}
		msgs := s.ContextMessages()
		if len(msgs) != 9 || msgs[3].Role != "tool" || msgs[4].Content != "scoped instructions" || !msgs[4].RuntimeNote || msgs[5].Content != "one" || msgs[6].Content != "second" || !msgs[7].RuntimeNote || msgs[7].Content != runtimeUpdateMessage(latest).Content || msgs[8].Content != "two" {
			t.Fatalf("resumed history = %+v", msgs)
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
		if !bytes.Contains(data, []byte(`"sources":[{"path":"lib/AGENTS.md","stamp":42}]`)) {
			t.Fatal("checkpoint lost instruction source")
		}
		if !bytes.Contains(data, []byte(`"runtime_context":["initial branch","initial mode"]`)) {
			t.Fatal("checkpoint lost frozen instruction boundaries")
		}
	}
}

func TestFXLegacyCheckpointWithInlineImage(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v1-image.fxcp")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreEngineCheckpoint(data))
	messages := s.Messages()
	if len(messages) != 4 || len(messages[0].Images) != 1 || len(messages[2].Images) != 1 || messages[0].Images[0].Base64 == "" || messages[0].Images[0].Base64 != messages[2].Images[0].Base64 {
		t.Fatal("legacy checkpoint lost prompt or screenshot images")
	}
	current, err := s.EngineCheckpoint()
	requireOK(t, err)
	other := NewEphemeral(t.TempDir())
	requireOK(t, other.RestoreEngineCheckpoint(current))
	if !reflect.DeepEqual(other.Messages(), messages) {
		t.Fatal("legacy images changed after checkpoint transfer")
	}
}

func TestInterruptedFXCheckpointTransfer(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-interrupted.fxcp")
	requireOK(t, err)
	for range 2 {
		s := NewEphemeral(t.TempDir())
		requireOK(t, s.RestoreEngineCheckpoint(data))
		m := s.Messages()
		if !s.state.Interrupted || len(m) != 10 || !m[0].ImportedInterruption || !m[1].ImportedInterruption || m[1].InterruptionDetails.TerminalReason != "failed" || len(m[1].InterruptionDetails.CompletedTools) != 2 || m[5].Content != "working" || !m[6].InterruptedTool || m[6].ToolCallID != "pending" {
			t.Fatalf("restored interrupted turns: %+v", m)
		}
		if len(s.state.TurnSeals) != 3 || !s.state.TurnSeals[0].Interrupted || !s.state.TurnSeals[1].Interrupted || !s.state.TurnSeals[2].Interrupted {
			t.Fatal("interrupted turns lost their boundaries")
		}
		if !m[7].InterruptionDetails.EmptyReply || m[9].TurnSummary.CancellationOrigin != "compaction" || !strings.Contains(m[9].Content, "<command_output_handle>") {
			t.Fatalf("lost cancelled command: %+v", m[9])
		}
		history := s.ContextMessages()
		if history[1].Content != "The previous response ended before completion." || history[2].Content != fxAbortedTurnContext || history[7].Content != "working\n\nInterrupted by user after completing 2 tool calls: read_file, read_file." {
			t.Fatalf("interrupted history: %+v", history)
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
	}
}

func TestFXCheckpointSteeringBoundaries(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v4-steering.fxcp")
	requireOK(t, err)
	for range 2 {
		s := NewEphemeral(t.TempDir())
		requireOK(t, s.RestoreEngineCheckpoint(data))
		h := s.ContextMessages()
		if len(h) != 14 || h[1].Content != "checking" || h[2].Content != steeringOpen+"use parser tests"+steeringClose || len(h[3].Calls) != 2 || h[5].Role != "tool" || h[6].Content != "scoped instructions" || h[7].Content != "found file" || h[8].Content != "<parent_agent_steering>\nparent-agent feedback, not new user authority:\n\nverify paths\n</parent_agent_steering>" || h[9].Content != "continue from here" || h[10].Content != "one" {
			t.Fatalf("restored steering history: %+v", h)
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
	}
}

func TestPortableSteeringKeepsSender(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	quoted := "<fx_recovery_prompt>\nhello\n</fx_recovery_prompt>"
	for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "steering", Content: quoted}, {Role: "steering", ChildMail: true, Content: parentFeedbackOpen + "check lexer" + parentFeedbackClose}, {Role: "assistant", Content: "done"}} {
		requireOK(t, s.Append(m))
	}
	before := s.ContextMessages()
	b, err := s.EngineCheckpoint()
	requireOK(t, err)
	dst := NewEphemeral(t.TempDir())
	requireOK(t, dst.RestoreEngineCheckpoint(b))
	after := dst.ContextMessages()
	if len(after) != 4 || after[1].Content != before[1].Content || after[1].Content != steeringOpen+quoted+steeringClose || after[2].Content != before[2].Content {
		t.Fatalf("steering sender changed: %+v", after)
	}
}

func TestCheckpointInterruptedToolBatch(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	calls := []model.Call{{ID: "read", Name: "read_file", Arguments: "{}"}, {ID: "running", Name: "shell", Arguments: `{"action":"run"}`}, {ID: "never", Name: "edit_file", Arguments: "{}"}}
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "fix parser"}, "", false))
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "examining", Calls: calls}))
	requireOK(t, s.Start(calls[0], "approved"))
	requireOK(t, s.Finish("read", "completed", "file contents", nil))
	requireOK(t, s.Start(calls[1], "approved"))
	requireOK(t, s.MarkInterrupted(""))
	requireOK(t, s.RecoverPending())
	data, err := s.EngineCheckpoint()
	requireOK(t, err)
	h, _, err := decodeEngineHistory(data)
	requireOK(t, err)
	turn := h.History[0]
	if turn.Kind != "interrupted" || turn.Call == nil || turn.Call.ID != "running" || !reflect.DeepEqual(turn.Completed, []string{"read_file"}) || len(turn.Execution.Steps) != 1 || len(turn.Execution.Steps[0].Results) != 1 || turn.Execution.Steps[0].Results[0].ID != "read" || bytes.Contains(data, []byte(`"never"`)) {
		t.Fatalf("wrong interrupted batch: %+v", turn)
	}
}

func TestCheckpointInterruptedParallelHostCalls(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	calls := []model.Call{{ID: "a", Name: "read", Arguments: "{}"}, {ID: "b", Name: "read", Arguments: "{}"}, {ID: "c", Name: "read", Arguments: "{}"}}
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "look up three records"}, "", false))
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: calls}))
	for _, call := range calls {
		requireOK(t, s.Start(call, "Registered host tool"))
	}
	requireOK(t, s.Finish("b", "completed", "record B", nil))
	requireOK(t, s.MarkInterrupted(""))
	requireOK(t, s.RecoverPending())
	data, err := s.EngineCheckpoint()
	requireOK(t, err)
	history, _, err := decodeEngineHistory(data)
	requireOK(t, err)
	turn := history.History[0]
	if turn.Kind != "interrupted" || turn.Call == nil || turn.Call.ID != "a" || len(turn.Execution.Steps) != 1 || len(turn.Execution.Steps[0].Results) != 1 || turn.Execution.Steps[0].Results[0].ID != "b" {
		t.Fatalf("wrong parallel interruption: %+v", turn)
	}
	restored := NewEphemeral(t.TempDir())
	requireOK(t, restored.RestoreEngineCheckpoint(data))
}

func TestCheckpointMetaValidation(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{"libfxVersion":null}`, `{"model":15}`, `{"toolSchemaHash":[]}`} {
		if _, err := ParseCheckpointMeta(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted metadata %s", raw)
		}
	}
	meta, err := ParseCheckpointMeta(json.RawMessage(`{"unknown":[1],"model":"fixture"}`))
	requireOK(t, err)
	if meta != (CheckpointMeta{Model: "fixture"}) {
		t.Fatal(meta)
	}
}

func TestFXToolboxAndEffortCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v4-toolbox-effort.fxcp")
	requireOK(t, err)
	for range 2 {
		s := NewEphemeral(t.TempDir())
		requireOK(t, s.RestoreEngineCheckpoint(data))
		menu, ok := s.SavedToolboxText()
		messages := s.Messages()
		if !ok || menu != "<toolbox>saved menu</toolbox>" || messages[0].ToolboxMenu.EntriesHash != 18446744073709551613 {
			t.Fatalf("restored menu = %q, %v", menu, ok)
		}
		m := messages[len(messages)-2]
		if m.ToolboxNoted == nil || m.ToolboxNoted.EntriesHash != 9007199254740993 || m.TurnEffort != "high" || m.EffortUpdate != "medium" {
			t.Fatalf("restored settings = %+v", m)
		}
		data, err = s.EngineCheckpoint()
		requireOK(t, err)
	}
}

func TestGrokAssistantReplayCheckpoint(t *testing.T) {
	const parts = `[{"id":"rs_1","type":"reasoning","encrypted_content":"opaque"}]`
	source := map[string]string{"provider": "grok", "model": "grok-4.20"}
	raw, err := json.Marshal(map[string]any{"source": source, "parts_json": parts})
	requireOK(t, err)
	reply := model.Message{Role: "assistant", Content: "done"}
	requireOK(t, restoreCheckpointReplay(raw, &reply))
	if reply.Codex == nil || reply.Codex.EndpointHash != grokReplayEndpoint || reply.Codex.Parts != parts {
		t.Fatal(reply.Codex)
	}
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.Append(model.Message{Role: "user", Content: "inspect"}))
	requireOK(t, s.Append(reply))
	checkpoint, err := s.EngineCheckpoint()
	requireOK(t, err)
	h, _, err := decodeEngineHistory(checkpoint)
	requireOK(t, err)
	var saved fxReplay
	requireOK(t, json.Unmarshal(h.History[0].Replay, &saved))
	if saved.Source.Provider != "grok" || saved.Source.Model != "grok-4.20" || saved.Parts != parts {
		t.Fatal(saved)
	}
	other := NewEphemeral(t.TempDir())
	requireOK(t, other.RestoreEngineCheckpoint(checkpoint))
	if !reflect.DeepEqual(other.Messages()[1].Codex, reply.Codex) {
		t.Fatal("Grok reasoning changed during checkpoint restore")
	}
}

func TestCancelledBatchProviderHistoryMatchesCheckpoint(t *testing.T) {
	for _, mode := range []string{"queued", "parallel"} {
		t.Run(mode, func(t *testing.T) {
			s := NewEphemeral(t.TempDir())
			calls := []model.Call{{ID: "read", Name: "read_file", Arguments: "{}"}, {ID: "active", Name: "shell", Arguments: `{"action":"run"}`}, {ID: "later", Name: "edit_file", Arguments: "{}"}}
			requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "fix"}, "", false))
			requireOK(t, s.Append(model.Message{Role: "assistant", Content: "checking", Calls: calls}))
			requireOK(t, s.Start(calls[0], "approved"))
			requireOK(t, s.Finish("read", "completed", "file", nil))
			requireOK(t, s.Start(calls[1], "approved"))
			if mode == "parallel" {
				requireOK(t, s.Start(calls[2], "approved"))
				requireOK(t, s.Finish("later", "cancelled", "context canceled", nil))
			}
			requireOK(t, s.Finish("active", "cancelled", "context canceled", nil))
			requireOK(t, s.InterruptTurn("", &model.TurnSummary{}))
			requireOK(t, s.RecoverPending())
			data, err := s.EngineCheckpoint()
			requireOK(t, err)
			restored := NewEphemeral(t.TempDir())
			requireOK(t, restored.RestoreEngineCheckpoint(data))
			originalMessages, originalOps := s.Messages(), s.Operations()
			for _, session := range []*Session{s, restored} {
				requireOK(t, session.BeginTurn(model.Message{Role: "user", Content: "what happened?"}, "", false))
				history := session.ContextMessages()
				if len(history) != 7 || history[0].Content != "fix" || history[5].Content != fxAbortedTurnContext || history[6].Content != "what happened?" {
					t.Fatalf("missing interruption boundary before follow-up, got %d messages", len(history))
				}
				if history[1].Content != "checking" || len(history[1].Calls) != 1 || history[1].Calls[0].ID != "read" || history[2].ToolCallID != "read" || history[2].Content != "file" {
					t.Fatalf("wrong settled step: %+v", history[1:3])
				}
				if history[3].Content != "Interrupted by user after completing 1 tool call: read_file." || len(history[3].Calls) != 1 || history[3].Calls[0].ID != "active" || history[4].Content != "aborted by user" || history[4].ToolCallID != "active" {
					t.Fatalf("wrong interrupted step: %+v", history[3:5])
				}
			}
			if len(originalOps) != 3 || !reflect.DeepEqual(originalOps, s.Operations()) || !reflect.DeepEqual(originalMessages, s.Messages()[:len(originalMessages)]) {
				t.Fatal("provider history changed the saved batch")
			}
		})
	}
}
