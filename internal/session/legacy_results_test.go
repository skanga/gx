package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResumeLegacyToolBatch(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "legacy-tools"
	dir := filepath.Join(root, "sessions", id)
	for _, sub := range []string{"tool-results", "logs/commands"} {
		requireOK(t, os.MkdirAll(filepath.Join(dir, sub), 0700))
	}
	save := func(path string, data []byte) {
		t.Helper()
		requireOK(t, os.WriteFile(filepath.Join(dir, path), data, 0600))
	}
	meta, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	save("session.json", meta)

	digest := func(data []byte) string { sum := sha256.Sum256(data); return fmt.Sprintf("%x", sum[:8]) }
	var replay bytes.Buffer
	replay.WriteString("FXRPLY01")
	for i, chunk := range []string{"first\n", "last\n"} {
		replay.WriteByte(byte(i))
		requireOK(t, binary.Write(&replay, binary.LittleEndian, uint64(len(chunk))))
		replay.WriteString(chunk)
	}
	replayHandle := "fx-command-replay-" + strings.Repeat("a", 32) + "-" + digest(replay.Bytes()) + ".bin"
	save("logs/commands/"+replayHandle, replay.Bytes())
	var events []any
	event := func(kind string, data any) {
		events = append(events, map[string]any{"schema_version": 3, "seq": len(events) + 1, "timestamp_ms": 100, "event": map[string]any{kind: data}})
	}
	event("user", map[string]any{"text": "read both", "images": []any{}})
	event("assistant", map[string]any{"text": "Checking"})
	for _, call := range []string{"left", "right"} {
		event("tool_call", map[string]any{"call_id": call, "tool_name": "shell", "arguments_json": "{}"})
	}
	pack := []byte(`[{"type":"image","mimeType":"image/gif","data":"R0lGODlhAQABAA==","source_ref":"editor-image"}]`)
	imageHandle := "image-result-shell-" + digest([]byte("left")) + "-" + digest(pack) + ".txt"
	save("tool-results/"+imageHandle, pack)
	handles := map[string]string{}
	for _, call := range []string{"right", "left"} {
		body := []byte("body of " + call)
		handle := "result-shell-" + digest([]byte(call)) + "-" + digest(body) + ".txt"
		handles[call] = handle
		save("tool-results/"+handle, body)
		data := map[string]any{"call_id": call, "tool_name": "shell", "status": "success", "artifact_ref": handle, "stored_bytes": len(body), "preview": "body", "completeness": "complete"}
		if call == "left" {
			data["tool_image_handle"] = imageHandle
			data["command_replay_ref"] = replayHandle
			data["command_replay_bytes"] = fmt.Sprint(replay.Len())
			data["completeness"] = 1
			data["status"] = "00"
			data["stored_bytes"] = fmt.Sprint(len(body))
		}
		event("tool_result", data)
	}
	event("assistant", map[string]any{"text": "done"})
	event("turn_completed", map[string]any{"files": []any{}})
	var log bytes.Buffer
	for _, record := range events {
		requireOK(t, json.NewEncoder(&log).Encode(record))
	}
	save("events.jsonl", log.Bytes())
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	sum := sha256.Sum256(replay.Bytes())
	index := filepath.Join(root, "shell-replays", fmt.Sprintf("gx-replay-%x.bin.frames", sum[:16]))
	frames, err := os.ReadFile(index)
	requireOK(t, err)
	if len(frames) != 18 || frames[0] != 0 || frames[9] != 1 {
		t.Fatalf("saved frame headers: %x", frames)
	}
	changed := bytes.Clone(frames)
	changed[0] = 1
	requireOK(t, os.WriteFile(index, changed, 0600))
	report, err := ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 0 || len(report.Skipped) != 0 {
		t.Fatal(report)
	}
	_, err = os.Stat(dir)
	requireOK(t, err)
	requireOK(t, os.WriteFile(index, frames, 0600))
	report, err = ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 0 || len(report.Skipped) != 0 {
		t.Fatal(report)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("expected verified tool batch to be cleaned", err)
	}
	s, err = OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	msgs := s.Messages()
	if len(msgs) != 5 || len(msgs[1].Calls) != 2 || msgs[1].Calls[0].ID != "left" || msgs[1].Content != "Checking" || msgs[2].Content != "body of right" || !strings.Contains(msgs[3].Content, "<tool_result_handle>"+handles["left"]+"</tool_result_handle>") {
		t.Fatalf("restored provider history: %+v", msgs)
	}
	for call, h := range handles {
		got, err := s.ToolResult(h)
		if err != nil || got != "body of "+call {
			t.Fatalf("lookup %s: %q, %v", h, got, err)
		}
	}
	requireOK(t, s.RecallToolImages(imageHandle))
	if got := s.ContextMessages()[3]; len(got.Images) != 1 || got.Images[0].SourceRef != "editor-image" || got.Images[0].Base64 != "R0lGODlhAQABAA==" {
		t.Fatalf("imported images: %+v", got.Images)
	}
	fork, err := ForkID(root, repo, id)
	requireOK(t, err)
	if !fork.FilesComplete {
		t.Fatal("fork lost image pack")
	}
	child, err := OpenID(root, repo, fork.ForkID)
	requireOK(t, err)
	requireOK(t, child.RecallToolImages(imageHandle))
	requireOK(t, child.Close())
	f, err := s.OpenShellReplay(replayHandle)
	requireOK(t, err)
	defer f.Close()
	raw, err := io.ReadAll(f)
	requireOK(t, err)
	if string(raw) != "first\nlast\n" {
		t.Fatalf("decoded output %q", raw)
	}
	d, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	results := d.History[0].Execution.Steps[0].Results
	if len(results) != 2 || results[0].ID != "right" || results[1].ID != "left" || results[0].Output != "body" || !results[1].Truncated || results[1].Output != msgs[3].Content {
		t.Fatalf("inspected results: %+v", results)
	}
}

func TestLegacyDamagedResultBody(t *testing.T) {
	dir := t.TempDir()
	requireOK(t, os.Mkdir(filepath.Join(dir, "tool-results"), 0700))
	const handle = "result-shell-70a192405eaee816-83e94389437f0489.txt"
	call := InspectCall{ID: "conv-long-run", Name: "shell", Arguments: "{}"}
	r := InspectResult{ResultMetadata: &ResultMetadata{Handle: handle}, ID: call.ID, Name: call.Name, Status: "success", Output: "prefix", StoredBytes: 10}
	for _, contents := range []string{"", "wrong body"} {
		if contents != "" {
			requireOK(t, os.WriteFile(filepath.Join(dir, "tool-results", handle), []byte(contents), 0600))
		}
		op, msg, err := importLegacyResult(fxArtifacts{dir: dir}, call, r, 0, "", nil)
		requireOK(t, err)
		if op.Legacy.HasBody || !strings.Contains(msg.Content, "could not be restored") {
			t.Fatalf("damaged sidecar used: %+v", msg)
		}
	}
}

func TestLegacyResultFrameRefusesMalformedResults(t *testing.T) {
	const required = `"call_id":"c","tool_name":"shell","artifact_ref":"saved.txt","status":"success","stored_bytes":0,"completeness":"complete"`
	for _, field := range []string{
		`"command_replay_ref":"log"`, `"command_replay_bytes":0`, `"inline_output":"overridden"`,
		`"permission_feedback":[null]`, `"review_feedback":true`, `"provider_native":null`,
		`"preview":"` + strings.Repeat("é", 2049) + `"`, `"output_bytes":-1`,
	} {
		line := fmt.Sprintf(`{"seq":3,"timestamp_ms":0,"event":{"tool_result":{%s,%s}}}`, required, field)
		if _, err := decodeLegacyFrame([]byte(line), 3, true); err == nil || err.Error() != "events.jsonl line 3 is not a valid event" {
			t.Errorf("field %.80s: %v", field, err)
		}
	}
}
