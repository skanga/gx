package session

import (
	"crypto/sha256"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFXCompactedResume(t *testing.T) {
	repo, root := t.TempDir(), t.TempDir()
	const id = "journal12345"
	dir := filepath.Join(root, "sessions", "v2", id)
	requireOK(t, os.MkdirAll(filepath.Join(dir, "blobs"), 0700))
	requireOK(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0600))
	var lines strings.Builder
	seq := 0
	record := func(body string) {
		seq++
		line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, seq, seq, body)
		fmt.Fprintf(&lines, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
	}
	blob := func(content string) string {
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), []byte(content), 0600))
		return digest
	}
	record(fmt.Sprintf(`"kind":"session_created","role":"root","host":"app","workspace":%q,"id":%q`, repo, id))
	record(`"kind":"set","key":"prefs","value":{"model":"fixture","effort":"auto","fast_mode":false}`)
	var movedHandle, movedDigest string
	for i := 1; i <= 3; i++ {
		record(fmt.Sprintf(`"kind":"turn_started","turn":%d`, i))
		item := func(kind, data string) {
			record(fmt.Sprintf(`"kind":"item","turn":%d,"type":%q,"data":%s`, i, kind, data))
		}
		item("user", fmt.Sprintf(`{"text":"prompt%d","images":[]}`, i))
		if i == 2 {
			for j := 1; j <= 2; j++ {
				value := fmt.Sprintf("tool result %d", j)
				digest := blob(value)
				item("tool_call", fmt.Sprintf(`{"call_id":"c%d","tool_name":"read_file","arguments_json":"{}"}`, j))
				handle := "result-" + digest + ".txt"
				if j == 2 {
					handle = "result-read_file-0123456789abcdef-" + digest[:16] + ".txt"
					movedHandle, movedDigest = handle, digest
				}
				item("tool_result", fmt.Sprintf(`{"call_id":"c%d","tool_name":"read_file","status":"success","artifact_ref":%q,"stored_bytes":%d,"completeness":"complete"}`, j, handle, len(value)))
				if j == 1 {
					item("steering", `{"text":"covered steering"}`)
				}
			}
			item("steering", `{"text":"kept steering"}`)
		}
		item("assistant", fmt.Sprintf(`{"text":"reply%d"}`, i))
		item("turn_end", `{"files":[]}`)
		record(fmt.Sprintf(`"kind":"turn_committed","turn":%d`, i))
		if i == 1 {
			record(`"kind":"compacted","data":{"summary":"obsolete","removed_turn_count":1,"compaction_count":1}`)
		}
		if i == 2 {
			recordMap := blob(fmt.Sprintf(`{"compacted-T1.txt":"%s"}`, blob("T1 saved title\nrecord fingerprint")))
			record(fmt.Sprintf(`"kind":"set","key":"compaction_records","value":{"map":"%s"}`, recordMap))
			record(`"kind":"compacted","data":{"summary":"latest","removed_turn_count":1,"compaction_count":2,"keep_from_turn":2,"keep_tool_steps":1,"keep_steering":1}`)
		}
	}
	const download = "artifact-123-0123456789abcdef.pdf"
	const document = "%PDF-1.7\x00saved document"
	const oldBody = "output from the replaced open turn"
	oldHash := blob(oldBody)
	oldHandle := "result-shell-0123456789abcdef-" + oldHash[:16] + ".txt"
	const replay = "FXRPLY01\x00\x04\x00\x00\x00\x00\x00\x00\x00done"
	replayHash := blob(replay)
	replayHandle := "fx-command-replay-" + strings.Repeat("a", 32) + "-" + replayHash[:16] + ".bin"
	movedMap := blob(fmt.Sprintf(`{"logs/commands/%s":"%s","tool-results/%s":"%s","tool-results/compacted-M1.txt":"%s","tool-results/compacted-T1.txt":"%s","tool-results/%s":"%s","artifacts/web-fetch/%s":"%s"}`, replayHandle, replayHash, movedHandle, movedDigest, blob("M1 earlier prompt"), blob("T1 superseded record"), oldHandle, oldHash, download, blob(document)))
	record(fmt.Sprintf(`"kind":"set","key":"moved_files","value":{"map":"%s"}`, movedMap))
	requireOK(t, os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(lines.String()), 0600))
	for pass := range 2 {
		if pass == 1 {
			requireOK(t, os.RemoveAll(dir))
		}
		s, err := OpenID(root, repo, id)
		requireOK(t, err)
		path, err := s.WebArtifactPath(download)
		requireOK(t, err)
		data, err := os.ReadFile(path)
		requireOK(t, err)
		if string(data) != document {
			t.Fatal("moved download lost its data")
		}
		result, err := s.ToolResult(movedHandle)
		requireOK(t, err)
		if result != "tool result 2" {
			t.Fatalf("moved result: %q", result)
		}
		for handle, want := range map[string]string{"compacted-M1.txt": "M1 earlier prompt", oldHandle: oldBody} {
			got, err := s.ToolResult(handle)
			requireOK(t, err)
			if got != want {
				t.Fatalf("%s returned %q", handle, got)
			}
		}
		messages := s.ContextMessages()
		body, err := s.ToolResult("T1")
		requireOK(t, err)
		if body != "T1 saved title\nrecord fingerprint" {
			t.Fatal(body)
		}
		matches, err := s.SearchArchive([]string{"fingerprint"})
		requireOK(t, err)
		if !strings.Contains(matches, "T1") || !strings.Contains(matches, "fingerprint") {
			t.Fatal(matches)
		}
		requireOK(t, s.Close())
		if len(messages) != 8 || messages[0].Role != "user" || !strings.Contains(messages[0].Content, "latest") || messages[1].Content != "prompt2" || len(messages[2].Calls) != 1 || messages[2].Calls[0].ID != "c2" || messages[3].Content != "tool result 2" || !strings.Contains(messages[4].Content, "kept steering") || messages[5].Content != "reply2" || messages[6].Content != "prompt3" || messages[7].Content != "reply3" {
			t.Fatalf("restored context: %+v", messages)
		}
		d, err := Inspect(root, repo, id, 0)
		requireOK(t, err)
		if len(d.History) != 5 || d.History[1].Summary != "obsolete" || d.History[3].Summary != "latest" || len(d.History[2].Execution.Steering) != 2 {
			t.Fatalf("archive: %+v", d)
		}
	}
	recovered, err := Recover(root, repo, id)
	requireOK(t, err)
	if recovered.Status != "recovered" {
		t.Fatal(recovered)
	}
	dst, err := OpenID(root, repo, recovered.RecoveredID)
	requireOK(t, err)
	defer dst.Close()
	for handle, want := range map[string]string{oldHandle: oldBody, movedHandle: "tool result 2", "compacted-M1.txt": "M1 earlier prompt", "T1": "T1 saved title\nrecord fingerprint"} {
		got, err := dst.ToolResult(handle)
		if err != nil || got != want {
			t.Errorf("recovered %s = %q, %v", handle, got, err)
		}
	}
	f, err := dst.OpenShellReplay(replayHandle)
	requireOK(t, err)
	raw, err := io.ReadAll(f)
	requireOK(t, f.Close())
	requireOK(t, err)
	if string(raw) != "done" {
		t.Fatal(string(raw))
	}

	// Damage only the detached outputs. The retained turn ledger is still valid.
	requireOK(t, os.WriteFile(f.Name(), []byte("oops"), 0600))
	dst.state.RecoveredOutputs.Results[oldHandle] = "changed"
	requireOK(t, dst.save(dst.state))
	damaged, err := Recover(root, repo, dst.ID())
	requireOK(t, err)
	if damaged.Status != RecoveryWithUnverifiedArtifacts {
		t.Fatal(damaged)
	}
	clean, err := OpenID(root, repo, damaged.RecoveredID)
	requireOK(t, err)
	defer clean.Close()
	if _, err := clean.ToolResult(oldHandle); err == nil {
		t.Fatal("accepted modified result")
	}
	if _, err := clean.OpenShellReplay(replayHandle); err == nil {
		t.Fatal("accepted modified replay")
	}
	if got, err := clean.ToolResult(movedHandle); err != nil || got != "tool result 2" {
		t.Fatal(got, err)
	}
}

func TestFXCompactedCopyHistoryCount(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "compactedFork"
	var records []string
	for i := 1; i <= 4; i++ {
		records = append(records, fmt.Sprintf(`"kind":"turn_started","turn":%d`, i), fmt.Sprintf(`"kind":"item","turn":%d,"type":"user","data":{"text":"prompt %d","images":[]}`, i, i), fmt.Sprintf(`"kind":"item","turn":%d,"type":"assistant","data":{"text":"done"}`, i), fmt.Sprintf(`"kind":"item","turn":%d,"type":"turn_end","data":{"files":[]}`, i), fmt.Sprintf(`"kind":"turn_committed","turn":%d`, i))
		if i == 3 {
			records = append(records, `"kind":"compacted","data":{"summary":"earlier work","removed_turn_count":3,"compaction_count":1}`)
		}
	}
	// This newer summary is outside the last finished turn.
	records = append(records, `"kind":"compacted","data":{"summary":"after the fork point","removed_turn_count":4,"compaction_count":2}`)
	fxFamilyFixture(t, root, repo)(id, "root", "", records...)
	for _, imported := range []bool{false, true} {
		if imported {
			s, err := OpenStoredID(root, repo, id)
			requireOK(t, err)
			requireOK(t, s.Close())
		}
		fork, err := ForkID(root, repo, id)
		requireOK(t, err)
		copy, err := Recover(root, repo, id)
		requireOK(t, err)
		if fork.Turns != 2 || copy.Turns != 2 {
			t.Fatalf("imported=%t: fork %+v, recovery %+v", imported, fork, copy)
		}
		for _, dest := range []string{fork.ForkID, copy.RecoveredID} {
			d, err := Inspect(root, repo, dest, 0)
			requireOK(t, err)
			if len(d.History) != 5 || d.History[3].CompactedSummary == nil {
				t.Fatal(d)
			}
		}
	}
}

func TestFXCompactedChildFork(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	write("parentRoot", "root", "",
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"delegate","images":[]}`,
		`"kind":"child_spawned","child":"childLog","work_id":"w","data":{"agent":"helper"}`,
		`"kind":"child_finished","child":"childLog","work_id":"w","outcome":"ok","data":{"report":false}`,
		`"kind":"item","turn":1,"type":"assistant","data":{"text":"done"}`,
		`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":1`)
	write("childLog", "child", `,"parent":"parentRoot"`,
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"review","images":[]}`,
		`"kind":"item","turn":1,"type":"assistant","data":{"text":"reviewed"}`,
		`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":1`,
		`"kind":"compacted","data":{"summary":"review done","removed_turn_count":1,"compaction_count":1}`)
	fork, err := ForkID(root, repo, "parentRoot")
	requireOK(t, err)
	s, err := OpenStoredID(root, repo, "parentRoot")
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(filepath.Join(root, "sessions", "v2")))
	for _, id := range []string{"parentRoot", fork.ForkID} {
		d, err := Inspect(root, repo, id+"/helper", 0)
		requireOK(t, err)
		if len(d.History) != 2 || d.History[1].CompactedSummary == nil || d.History[1].CompactedSummary.Summary != "review done" {
			t.Fatal(d)
		}
	}
}

func TestFXCheckpointRefoldsOnlyRetainedReasoning(t *testing.T) {
	const payload = "fx-compactor-v1\n" + `{"earlier":"saved work"}`
	for _, tc := range []struct {
		name, summary           string
		signedTurn              int
		openCut, keptStep, want bool
	}{
		{name: "covered step", summary: payload},
		{name: "archived reply", summary: payload, signedTurn: 1},
		{name: "retained reply", summary: payload, signedTurn: 2, want: true},
		{name: "later reply", summary: payload, signedTurn: 3},
		{name: "open turn retained", summary: payload, signedTurn: 2, openCut: true, keptStep: true, want: true},
		{name: "open turn fully covered", summary: payload, signedTurn: 2, openCut: true},
		{name: "later turn after open cut", summary: payload, signedTurn: 3, openCut: true, keptStep: true},
		{name: "plain summary", summary: "plain notes", signedTurn: 2, openCut: true, keptStep: true},
		{name: "legacy handoff", summary: "<context_handoff>Earlier work</context_handoff>", signedTurn: 2, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "refoldSource"
			const reasoning = `,"provider_replay":{"source":{"provider":"gateway","model":"openai/gpt-6"},"parts_json":"[{\"type\":\"reasoning\",\"text\":\"signed thought\"}]"}`
			cut := fmt.Sprintf(`{"summary":%q,"removed_turn_count":1,"compaction_count":1,"keep_from_turn":2,"keep_tool_steps":1}`, tc.summary)
			var records []string
			for turn := 1; turn <= 3; turn++ {
				replay := ""
				if turn == tc.signedTurn {
					replay = reasoning
				}
				records = append(records,
					fmt.Sprintf(`"kind":"turn_started","turn":%d`, turn),
					fmt.Sprintf(`"kind":"item","turn":%d,"type":"user","data":{"text":"prompt %d","images":[]}`, turn, turn))
				if turn == 2 {
					coveredReplay := ""
					if tc.signedTurn == 0 {
						coveredReplay = reasoning
					}
					records = append(records, fmt.Sprintf(`"kind":"item","turn":2,"type":"assistant","data":{"text":"covered step","standalone_response":true%s}`, coveredReplay))
					if tc.keptStep {
						records = append(records, `"kind":"item","turn":2,"type":"assistant","data":{"text":"kept step","standalone_response":true}`)
					}
					if tc.openCut {
						records = append(records, `"kind":"compacted","data":`+cut)
					}
				}
				records = append(records,
					fmt.Sprintf(`"kind":"item","turn":%d,"type":"assistant","data":{"text":"done"%s}`, turn, replay),
					fmt.Sprintf(`"kind":"item","turn":%d,"type":"turn_end","data":{"files":[]}`, turn),
					fmt.Sprintf(`"kind":"turn_committed","turn":%d`, turn))
				if turn == 2 && !tc.openCut {
					records = append(records, `"kind":"compacted","data":`+cut)
				}
			}
			fxFamilyFixture(t, root, repo)(id, "root", "", records...)
			for range 2 {
				s, err := OpenID(root, repo, id)
				requireOK(t, err)
				got := s.NeedsReasoningRefold()
				requireOK(t, s.Close())
				if got != tc.want {
					t.Fatalf("signed reasoning in %s triggered refold = %v", tc.name, got)
				}
			}
		})
	}
}
