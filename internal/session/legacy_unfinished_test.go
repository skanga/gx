package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestResumeUnfinishedLegacyFrames(t *testing.T) {
	const id = "LegacyOpen01"
	const user = `{"user":{"text":"review","images":[]}}`
	const reply = `{"assistant":{"text":"checking"}}`
	const call = `{"tool_call":{"call_id":"c1","tool_name":"shell","arguments_json":"{}"}}`
	const other = `{"tool_call":{"call_id":"c2","tool_name":"shell","arguments_json":"{}"}}`
	const result = `{"tool_result":{"call_id":"c1","tool_name":"shell","status":"success","artifact_ref":"result-shell-0000000000000000-0000000000000000.txt","output_bytes":4,"stored_bytes":4,"preview":"done","completeness":"complete"}}`
	for _, tc := range []struct {
		name             string
		records          []string
		steps            int
		pending, invalid bool
	}{
		{"prompt", nil, 0, false, false},
		{"standalone", []string{reply}, 1, false, false},
		{"pending call", []string{reply, call}, 0, true, false},
		{"answered call", []string{reply, call, result}, 1, false, false},
		{"incomplete batch", []string{reply, call, other, result}, 1, false, false},
		{"open batch without results", []string{reply, call, other}, 1, false, false},
		{"v2 event in legacy log", []string{`{"fx_resume_closed":0}`}, 0, false, true},
		{"damaged complete frame", []string{"{"}, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			meta := legacyFixtureHeader(id, repo)
			raw, err := json.Marshal(meta)
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), raw, 0600))
			var log bytes.Buffer
			for i, r := range append([]string{user}, tc.records...) {
				fmt.Fprintf(&log, "{\"schema_version\":3,\"seq\":%d,\"timestamp_ms\":1234,\"event\":%s}\n", i+1, r)
			}
			log.WriteString(`{"schema_version":3,"seq":`)
			path := filepath.Join(dir, "events.jsonl")
			requireOK(t, os.WriteFile(path, log.Bytes(), 0600))
			s, err := OpenStoredID(root, repo, id)
			if tc.invalid {
				if err == nil {
					s.Close()
					t.Fatal("accepted broken journal")
				}
				if _, err = readSnapshot(root, repo, id); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("published invalid session: %v", err)
				}
				return
			}
			requireOK(t, err)
			for i := 0; i < 2; i++ {
				if s.HasPendingTurn() || len(s.state.TurnSeals) != 1 || !s.state.TurnSeals[0].Interrupted {
					t.Fatalf("unexpected recovery: %+v", s.state)
				}
				if tc.name == "incomplete batch" || tc.name == "open batch without results" {
					msgs := s.Messages()
					if len(msgs) != 4 || len(msgs[1].Calls) != 2 || msgs[2].ToolCallID != "c1" || msgs[3].ToolCallID != "c2" || !msgs[3].ToolFailed || msgs[3].Content != fxUnfinishedToolResult {
						t.Fatal(msgs)
					}
					completed := tc.name == "incomplete batch"
					if msgs[2].ToolFailed == completed || completed && msgs[2].Content != "done" {
						t.Fatal(msgs)
					}
				}
				if tc.pending {
					msgs := s.Messages()
					if last := msgs[len(msgs)-1]; last.Role != "tool" || !last.ToolFailed || last.ToolCallID != "c1" {
						t.Fatal(msgs)
					}
				}
				requireOK(t, s.Close())
				if i == 0 {
					s, err = OpenStoredID(root, repo, id)
					requireOK(t, err)
				}
			}
			d, err := Inspect(root, repo, id, 0)
			requireOK(t, err)
			if len(d.History) != 1 {
				t.Fatal(d)
			}
			last := d.History[0]
			if last.Kind != "interrupted" || last.Assistant != nil || last.InterruptedTools == nil || len(last.Completed) != 0 || (last.Call != nil) != tc.pending {
				t.Fatal(last)
			}
			if tc.steps == 0 && last.Execution != nil || tc.steps != 0 && (last.Execution == nil || len(last.Execution.Steps) != tc.steps || *last.Execution.Steps[0].Assistant != "checking") {
				t.Fatal(last.Execution)
			}
			saved, err := os.ReadFile(path)
			requireOK(t, err)
			if !bytes.Equal(saved, log.Bytes()) {
				t.Fatal("source log changed")
			}
		})
	}
}

func TestLegacyCoverageInsideEarlierTurn(t *testing.T) {
	const user = `{"text":"inspect","images":[]}`
	const answer = `{"text":"early"}`
	const call = `{"call_id":"c","tool_name":"read_file","arguments_json":"{}"}`
	const result = `{"call_id":"c","tool_name":"read_file","status":"success","artifact_ref":"result-read_file-0000000000000000-0000000000000000.txt","stored_bytes":0,"preview":"","completeness":"complete"}`
	log := new(bytes.Buffer)
	seq := 0
	add := func(kind, data string) {
		seq++
		fmt.Fprintf(log, "{\"schema_version\":3,\"seq\":%d,\"timestamp_ms\":0,\"event\":{%q:%s}}\n", seq, kind, data)
	}
	add("user", user)
	add("assistant", answer)
	add("assistant", `{"text":"tool step"}`)
	add("tool_call", call)
	add("tool_result", result)
	add("steering", `{"text":"keep this instruction"}`)
	add("assistant", `{"text":"finished"}`)
	add("turn_completed", `{"files":[]}`)
	add("user", `{"text":"second","images":[]}`)
	add("context_checkpoint", `{"covers_through_seq":5,"summary":"earlier evidence"}`)
	state := snapshot{}
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.replayLegacyJournal(&state, t.TempDir(), log, nil, false))
	if len(state.Checkpoints) != 1 {
		t.Fatal(state.Checkpoints)
	}
	c := state.Checkpoints[0]
	if c.End != 0 || c.FX.ArchiveAfter != 1 || c.FX.Steps != 2 || c.FX.Steering != 0 {
		t.Fatalf("%+v %+v", c, c.FX)
	}
	retained := c.FX.retained(state.Messages)
	want := []string{"inspect", "keep this instruction", "finished", "second"}
	if len(retained) != len(want) {
		t.Fatal(retained)
	}
	for i, m := range retained {
		if m.Content != want[i] {
			t.Fatal(retained)
		}
	}
}

func writeLegacyCheckpointJournal(t *testing.T, root, repo, id string, events ...string) {
	t.Helper()
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	var log bytes.Buffer
	for i, e := range events {
		fmt.Fprintf(&log, `{"schema_version":3,"seq":%d,"timestamp_ms":1,"event":%s}`+"\n", i+1, e)
	}
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), log.Bytes(), 0600))
}

func TestResumeLegacyCheckpointInsideSignedTurn(t *testing.T) {
	for _, tc := range []struct {
		name       string
		signed     int
		coverage   int
		wantRefold bool
	}{
		{"covered step", 2, 5, false},
		{"retained step in open turn", 3, 5, false},
		{"reply after checkpoint", 4, 5, false},
		{"earlier completed turn", 1, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "LegacyOpenCut"
			reply := func(i int, standalone bool) string {
				replay := ""
				if i == tc.signed {
					replay = `,"provider_replay":{"source":{"provider":"gateway","model":"openai/gpt-6"},"parts_json":"[{\"type\":\"reasoning\",\"text\":\"fixture\"}]"}`
				}
				return fmt.Sprintf(`{"assistant":{"text":"reply %d","standalone_response":%t%s}}`, i, standalone, replay)
			}
			writeLegacyCheckpointJournal(t, root, repo, id,
				`{"user":{"text":"old","images":[]}}`, reply(1, false), `{"turn_completed":{"files":[]}}`,
				`{"user":{"text":"working","images":[]}}`, reply(2, true), reply(3, true),
				fmt.Sprintf(`{"context_checkpoint":{"covers_through_seq":%d,"summary":"fx-compactor-v1\n{\"earlier\":\"saved work\"}"}}`, tc.coverage),
				reply(4, false), `{"turn_completed":{"files":[]}}`,
			)
			for range 2 {
				s, err := OpenID(root, repo, id)
				requireOK(t, err)
				got := s.NeedsReasoningRefold()
				requireOK(t, s.Close())
				if got != tc.wantRefold {
					t.Fatalf("refold = %v, want %v", got, tc.wantRefold)
				}
			}
		})
	}
}

func TestLegacyCheckpointBeforeToolCall(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "LegacyCutStep"
	writeLegacyCheckpointJournal(t, root, repo, id,
		`{"user":{"text":"inspect","images":[]}}`,
		`{"assistant":{"text":"checking"}}`,
		`{"context_checkpoint":{"covers_through_seq":2,"summary":"earlier work"}}`,
		`{"tool_call":{"call_id":"read","tool_name":"read_file","arguments_json":"{}"}}`,
		`{"tool_result":{"call_id":"read","tool_name":"read_file","status":"success","artifact_ref":"result-read_file-0000000000000000-0000000000000000.txt","stored_bytes":0,"preview":"","completeness":"complete"}}`,
		`{"assistant":{"text":"done"}}`, `{"turn_completed":{"files":[]}}`,
	)
	for pass := range 2 {
		if pass == 1 {
			s, err := OpenID(root, repo, id)
			requireOK(t, err)
			history := s.ContextMessages()
			requireOK(t, s.Close())
			var found bool
			for _, message := range history {
				if message.Role == "assistant" && message.Content == "checking" && len(message.Calls) == 1 && message.Calls[0].ID == "read" {
					found = true
				}
			}
			if !found {
				t.Fatal("resuming discarded the open turn's tool call")
			}
		}
		d, err := Inspect(root, repo, id, 0)
		requireOK(t, err)
		if len(d.History) != 2 || d.History[1].Execution == nil {
			t.Fatalf("unexpected history: %+v", d.History)
		}
		steps := d.History[1].Execution.Steps
		if len(steps) != 1 || steps[0].Assistant == nil || *steps[0].Assistant != "checking" || len(steps[0].Calls) != 1 || len(steps[0].Results) != 1 {
			t.Fatalf("checking the file should be one tool exchange: %+v", steps)
		}
	}
}
