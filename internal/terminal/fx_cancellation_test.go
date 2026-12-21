package terminal

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
)

func TestFXSavedTranscriptAfterImportAndFork(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "cancelFx1234"
	dir := filepath.Join(root, "sessions", "v2", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var journal strings.Builder
	table := crc32.MakeTable(crc32.Castagnoli)
	seq := 0
	write := func(record string) {
		seq++
		line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, seq, seq, record)
		fmt.Fprintf(&journal, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), table))
	}
	write(fmt.Sprintf(`"kind":"session_created","id":%q,"workspace":%q,"role":"root","host":"app"`, id, repo))
	write(`"kind":"set","key":"prefs","value":{"model":"fixture","effort":"auto","fast_mode":false}`)
	for i, tc := range []struct{ tool, args, kind, data string }{
		{"shell", `{"command":"sleep 30"}`, "cancelled_command", `{"call_id":"c1","future":true}`},
		{"subagent", `{"action":"wait"}`, "cancelled_wait", `{"call_id":"c2","subagents":"lander, scout"}`},
		{"subagent", `{"action":"wait"}`, "cancelled_wait", `{"call_id":"c3"}`},
		{"subagent", `{"action":"wait"}`, "cancelled_wait", `{"call_id":"other","subagents":"wrong agent"}`},
		{"shell", `{"command":"unmatched command"}`, "cancelled_command", `{"call_id":"other"}`},
		{"toolbox", `{"run":"shell","arguments":{"command":"wrapped command"}}`, "cancelled_command", `{"call_id":"c6"}`},
	} {
		n := i + 1
		item := func(kind, data string) {
			write(fmt.Sprintf(`"kind":"item","turn":%d,"type":%q,"data":%s`, n, kind, data))
		}
		write(fmt.Sprintf(`"kind":"turn_started","turn":%d`, n))
		item("user", `{"text":"check","images":[]}`)
		args, _ := json.Marshal(tc.args)
		item("tool_call", fmt.Sprintf(`{"call_id":"c%d","tool_name":%q,"arguments_json":%s}`, n, tc.tool, args))
		item(tc.kind, tc.data)
		if n == 2 {
			item(tc.kind, `{"call_id":"c2","subagents":"bad\u001bname"}`)
			item(tc.kind, `{"$blob":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
		}
		item("interruption", `{"reason":"cancelled","files":[]}`)
		write(fmt.Sprintf(`"kind":"turn_interrupted","turn":%d,"reason":"cancel"`, n))
	}
	// fx saves the same receipt for a start and an ordinary message. Only
	// the later subagent_started item identifies which result started a child.
	body := []byte(`{"ok":true,"result":"Sent to scout, which works on it now."}`)
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	if err := os.Mkdir(filepath.Join(dir, "blobs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blobs", digest), body, 0600); err != nil {
		t.Fatal(err)
	}
	write(`"kind":"turn_started","turn":7`)
	item := func(kind, data string) { write(fmt.Sprintf(`"kind":"item","turn":7,"type":%q,"data":%s`, kind, data)) }
	item("user", `{"text":"ask scout twice","images":[]}`)
	for _, id := range []string{"start", "again"} {
		item("tool_call", fmt.Sprintf(`{"call_id":%q,"tool_name":"subagent","arguments_json":"{\"action\":\"message\",\"agent\":\"scout\",\"message\":\"ping\"}"}`, id))
	}
	item("subagent_started", `{"call_id":"again"}`) // A future result cannot own the marker.
	for _, id := range []string{"start", "again"} {
		item("tool_result", fmt.Sprintf(`{"call_id":%q,"tool_name":"subagent","status":"success","artifact_ref":"result-%s.txt","stored_bytes":%d,"completeness":"complete"}`, id, digest, len(body)))
	}
	item("subagent_started", `{"call_id":"start","future":1}`)
	item("subagent_started", `{"call_id":"start","call_id":"again"}`)
	item("subagent_started", `{"$blob":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	const encodedFailure = "Path not found: nowhere&quot;dir"
	const displayFailure = "Path not found: nowhere\"dir"
	const stopped = "fx stopped while this tool was running, so it may have partly run. Check its effects before running it again."
	const archivedPage = "page of earlier output"
	for _, tc := range []struct{ id, name, args, status, output string }{
		{"reopen", "read_tool_result", `{"handle":"T51","start_byte":4097}`, "success", archivedPage},
		{"reopen-mcp", "read_tool_result", `{"handle":"T52"}`, "success", archivedPage},
		{"stopped", "ask_user_question", `{"questions":[{"question":"Ship it?"}]}`, "failure", stopped},
		{"unavailable", "ask_user_question", `{"questions":[]}`, "failure", "no terminal to ask in"},
		{"failed", "read_file", `{"path":"missing"}`, "failure", encodedFailure},
	} {
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(tc.output)))
		if err := os.WriteFile(filepath.Join(dir, "blobs", digest), []byte(tc.output), 0600); err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(tc.args)
		item("tool_call", fmt.Sprintf(`{"call_id":%q,"tool_name":%q,"arguments_json":%s}`, tc.id, tc.name, args))
		item("tool_result", fmt.Sprintf(`{"call_id":%q,"tool_name":%q,"status":%q,"artifact_ref":"result-%s.txt","stored_bytes":%d,"completeness":"complete"}`, tc.id, tc.name, tc.status, digest, len(tc.output)))
	}
	item("opened_record", `{"call_id":"reopen-mcp","kind":"mcp","target":"mcp_s_\u001b[31mboom"}`)
	item("opened_record", `{"call_id":"reopen","kind":"future","target":"ignored"}`)
	item("opened_record", `{"call_id":"reopen","kind":"read","target":"src/client.rs","future":true}`)
	item("opened_record", `{"call_id":"reopen","kind":"write","target":"overwrite"}`)
	item("tool_display_output", `{"call_id":"reopen","display_output":"wrong status"}`)
	display, _ := json.Marshal(map[string]string{"call_id": "failed", "display_output": displayFailure})
	displayDigest := fmt.Sprintf("%x", sha256.Sum256(display))
	if err := os.WriteFile(filepath.Join(dir, "blobs", displayDigest), display, 0600); err != nil {
		t.Fatal(err)
	}
	item("tool_display_output", fmt.Sprintf(`{"$blob":%q}`, displayDigest))
	item("tool_display_output", `{"call_id":"failed","display_output":"overwrite"}`)
	// A later file change must never alter what the original edit showed.
	if err := os.WriteFile(filepath.Join(repo, "note.txt"), []byte("changed elsewhere"), 0600); err != nil {
		t.Fatal(err)
	}
	item("tool_call", `{"call_id":"edit","tool_name":"edit_file","arguments_json":"{}"}`)
	item("tool_result", fmt.Sprintf(`{"call_id":"edit","tool_name":"edit_file","status":"success","artifact_ref":"result-%s.txt","stored_bytes":%d,"completeness":"complete","committed_file_presentation":{"path":"note.txt","kind":"edited","lines":[{"kind":"notice","text":"preview only"}],"additions":1,"deletions":1,"truncated":true}}`, digest, len(body)))
	item("file_review", `{"$blob":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	item("file_review", `{"call_id":"edit","lifecycle_id":{"turn_id":7,"call_id":"edit"},"rows":[{"kind":"deletion","old_line":4,"text":"old line"},{"kind":"addition","new_line":4,"text":"saved change"}]}`)
	item("file_review", `{"call_id":"edit","lifecycle_id":{"turn_id":7,"call_id":"edit"},"rows":[]}`)
	item("assistant", `{"text":"done"}`)
	item("turn_end", `{"files":[]}`)
	write(`"kind":"turn_committed","turn":7`)
	if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(journal.String()), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(key string) {
		t.Helper()
		detail, err := session.Inspect(root, repo, filepath.Base(key), 0)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := json.Marshal(detail)
		if err != nil || !strings.Contains(string(saved), `"review_lines":[{"kind":"deletion","old_line":4`) {
			t.Fatalf("inspect %s lost saved review coordinates: %v", key, err)
		}
		s, err := session.OpenID(root, repo, key)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var short, full strings.Builder
		term := Terminal{Agent: &agent.Agent{Session: s}, Out: &short}
		term.transcript()
		for _, entry := range transcriptEntries(s.Messages(), s.Operations()) {
			fmt.Fprintln(&full, entry.text)
		}
		for _, text := range []string{short.String(), full.String()} {
			for _, row := range []string{"Cancelled sleep 30", "Cancelled wrapped command", "Cancelled wait for lander, scout", "Cancelled wait\n", "Started scout\n", "Messaged scout\n", "Reopened earlier read of client.rs", `Reopened earlier use of S to \x1b[31mboom`, displayFailure} {
				if strings.Count(text, row) != 1 {
					t.Fatalf("expected one %q in transcript:\n%s", row, text)
				}
			}
			if strings.Contains(text, encodedFailure) || strings.Contains(text, "overwrite") || strings.Contains(text, "wrong status") || strings.Contains(text, "wrong agent") || strings.Contains(text, "unmatched command") {
				t.Fatal(text)
			}
		}
		var compact strings.Builder
		raw := Terminal{Agent: &agent.Agent{Session: s}, Out: &compact, raw: true, Repo: repo}
		raw.transcript()
		for _, text := range []string{short.String(), compact.String(), full.String()} {
			if strings.Count(text, "Couldn't ask you · gx stopped") != 1 || !strings.Contains(text, "no terminal to ask in") || strings.Contains(text, stopped) || strings.Contains(text, "Ship it?") {
				t.Fatalf("stopped and failed questions not distinguished: %s", text)
			}
		}
		if !strings.Contains(compact.String(), "Re-read 2 earlier results from before compaction") {
			t.Fatalf("consecutive archive reads after import or fork:\n%s", compact.String())
		}
		for _, detail := range []string{"client.rs (T51)", `S to \x1b[31mboom (T52)`} {
			if !strings.Contains(full.String(), detail) {
				t.Fatalf("missing expanded archive row %q", detail)
			}
		}
		var diff strings.Builder
		term.Out = &diff
		term.command("/diff")
		for _, output := range []string{diff.String(), full.String()} {
			if !strings.Contains(output, "-old line") || !strings.Contains(output, "+saved change") || strings.Contains(output, "changed elsewhere") || strings.Contains(output, "preview only") {
				t.Fatalf("saved file review missing or replaced: %s", output)
			}
		}
		if _, _, ok := s.PopUndo(); ok {
			t.Fatal("imported rows became an undo snapshot")
		}
		receipts := 0
		originalFailure, originalPage, originalStopped := false, false, false
		for _, m := range s.ContextMessages() {
			if m.ToolCallID == "stopped" {
				originalStopped = m.ToolFailed && m.Content == stopped
			}
			if m.ToolCallID == "failed" {
				originalFailure = m.Content == encodedFailure
			}
			if m.ToolCallID == "reopen" {
				originalPage = m.Content == archivedPage
			}
			if m.Role == "tool" && m.ToolCallID != "edit" && m.Content == string(body) {
				receipts++
			}
			if strings.Contains(m.Content, "lander") {
				t.Fatalf("presentation leaked into provider history: %q", m.Content)
			}
		}
		if !originalFailure || !originalPage || !originalStopped {
			t.Fatal("provider history lost the original tool results")
		}
		if receipts != 2 {
			t.Fatalf("expected both original receipts, got %d", receipts)
		}
	}
	check(dir)
	check(id)
	fork, err := session.ForkID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	check(fork.ForkID)
}

func TestSubagentMessageActivity(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	defer s.Close()
	var out strings.Builder
	term := Terminal{Agent: &agent.Agent{Session: s}, Out: &out}
	call := model.Call{ID: "first", Name: "subagent", Arguments: `{"request":{"action":"message","agent":"worker"}}`}
	if err := s.Start(call, "approved"); err != nil {
		t.Fatal(err)
	}
	receipt := `{"ok":true,"result":"Sent to worker."}`
	if err := s.FinishTool(call.ID, "completed", session.ToolResultRecord{Text: receipt, SubagentStarted: true}); err != nil {
		t.Fatal(err)
	}
	term.observeTool(call, "worker", "completed", receipt, nil, true)
	if got := out.String(); got != "Started worker\n" {
		t.Fatalf("live row: %q", got)
	}
	for _, tc := range []struct{ result, want string }{
		{receipt, "Messaged worker"},
		{`{"result":"The earlier worker closed. This one starts with no history."}`, "Started worker"},
		{`{"delivery":"queued","result":"Sent into the running turn."}`, "Sent feedback to worker"},
		{`{"delivery":"not_applied"}`, "Feedback to worker not applied"},
	} {
		if got := subagentMessageEntry("worker", tc.result, false).text; got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestUncertainBatchReplayWarnsInsideOriginalTurn(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	calls := []model.Call{
		{ID: "a", Name: "shell", Arguments: `{"command":"command-a"}`},
		{ID: "b", Name: "ask_user_question", Arguments: `{"questions":[]}`},
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.Append(model.Message{Role: "user", Content: "First request"}))
	check(s.Append(model.Message{Role: "assistant", Calls: calls}))
	for _, call := range calls {
		check(s.Start(call, "approved"))
	}
	check(s.RecoverPending())
	check(s.Append(model.Message{Role: "user", Content: "Next request"}))
	edit := model.Call{ID: "edit", Name: "edit_file"}
	check(s.Append(model.Message{Role: "assistant", Calls: []model.Call{edit}}))
	check(s.Start(edit, "approved"))
	check(s.Finish(edit.ID, "uncertain", "edit durability could not be confirmed", nil))
	var out strings.Builder
	term := Terminal{Agent: &agent.Agent{Session: s}, Out: &out}
	term.transcript()
	before, after, found := strings.Cut(out.String(), "gx stopped before this turn finished")
	if !found || !strings.Contains(before, "First request") || !strings.Contains(after, "Next request") || !strings.Contains(after, "edit durability") || strings.Contains(after, "gx stopped") || !strings.Contains(before, "Failed command-a") || !strings.Contains(before, "Couldn't ask you · gx stopped") {
		t.Fatal(out.String())
	}
	full := fmt.Sprint(transcriptEntries(s.Messages(), s.Operations()))
	for _, call := range calls {
		if !strings.Contains(full, call.Arguments) {
			t.Fatalf("full transcript omitted %v", call)
		}
	}
}

func TestRestoredCommandOutputInFullTranscript(t *testing.T) {
	data, err := os.ReadFile("../session/testdata/engine-shell-output.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	s := session.NewEphemeral(t.TempDir())
	if err := s.RestoreEngineCheckpoint(data); err != nil {
		t.Fatal(err)
	}
	entries := transcriptEntries(s.Messages(), s.Operations())
	for i, e := range entries {
		if strings.Contains(e.text, "FAIL example.TestAdd") && i+1 < len(entries) && entries[i+1].text == "exit code 1" {
			return
		}
	}
	t.Fatalf("missing saved test output and exit code in %+v", entries)
}

func TestRestoredTerminalActionsInFullTranscript(t *testing.T) {
	data, err := os.ReadFile("../session/testdata/engine-terminal-actions.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	s := session.NewEphemeral(t.TempDir())
	if err := s.RestoreEngineCheckpoint(data); err != nil {
		t.Fatal(err)
	}
	want := []string{"Exited 3", "Terminated by signal 15", "Started", "Condition met", "Wait limit reached", "Cancelled", "Failed · terminal session was lost"}
	for _, entry := range transcriptEntries(s.Messages(), s.Operations()) {
		if len(want) > 0 && entry.text == want[0] {
			want = want[1:]
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing terminal transcript entries %q", want)
	}
}

func TestInterruptedLargeEditCheckpointTranscript(t *testing.T) {
	for _, call := range []model.Call{
		{ID: "edit", Name: "edit_file", Arguments: "{}"},
		{ID: "edit", Name: "toolbox", Arguments: `{"run":"edit_file","arguments":{}}`},
	} {
		t.Run(call.Name, func(t *testing.T) {
			repo := t.TempDir()
			s := session.NewEphemeral(repo)
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(s.Append(model.Message{Role: "user", Content: "fix the file"}))
			check(s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
			check(s.Start(call, "allowed"))
			common := strings.Repeat("unchanged\n", 2000)
			check(s.Finish(call.ID, "completed", "edited", &model.Edit{
				Path: "large.txt", Before: common + "broken\n" + common, After: common + "fixed\nextra\n" + common,
			}))
			check(s.MarkInterrupted("stopped"))
			data, err := s.EngineCheckpoint()
			check(err)
			restored := session.NewEphemeral(repo)
			check(restored.RestoreEngineCheckpoint(data))
			var out strings.Builder
			term := Terminal{Agent: &agent.Agent{Session: restored}, Out: &out, raw: true, Repo: repo}
			term.transcript()
			if strings.Count(out.String(), "Edited large.txt +2/-1") != 1 || strings.Contains(out.String(), "[toolbox]") {
				t.Fatal(out.String())
			}
			var full strings.Builder
			for _, entry := range transcriptEntries(restored.Messages(), restored.Operations()) {
				fmt.Fprintln(&full, entry.text)
			}
			if !strings.Contains(full.String(), "["+call.Name+"] "+call.Arguments) || !strings.Contains(full.String(), "[edit_file result] edited") {
				t.Fatal(full.String())
			}
			var recap turnRecap
			op := restored.Operations()[0]
			if op.Call != call {
				t.Fatalf("saved call changed from %+v to %+v", call, op.Call)
			}
			recap.observe(op)
			if got := recap.prefix(); got != "1 file changed +2 -1 · " {
				t.Fatal(got)
			}
			patch := restored.Diff()
			if strings.Count(patch, "1995 unchanged lines ⋯") != 2 || !strings.Contains(patch, "-broken\n+fixed\n+extra\n") {
				t.Fatal(patch)
			}
		})
	}
}

func TestReopenTurnCancelledBeforeFirstReply(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	if err := s.BeginTurn(model.Message{Role: "user", Content: "Check the edit"}, "", true); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkInterrupted(""); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = session.OpenStoredID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var scrollback strings.Builder
	term := Terminal{Agent: &agent.Agent{Session: s}, Out: &scrollback}
	term.transcript()
	_, messages, ops := s.TranscriptSince(0)
	var full strings.Builder
	for _, entry := range transcriptEntries(messages, ops) {
		fmt.Fprintln(&full, entry.text)
	}
	for _, text := range []string{scrollback.String(), full.String()} {
		prompt, notice := strings.Index(text, "Check the edit"), strings.Index(text, cancelledCommandNotice)
		if prompt < 0 || notice <= prompt || strings.Count(text, cancelledCommandNotice) != 1 {
			t.Fatal(text)
		}
	}
	if s.Messages()[0].TranscriptInterruption != "" {
		t.Fatal("display status leaked into conversation history")
	}
}
