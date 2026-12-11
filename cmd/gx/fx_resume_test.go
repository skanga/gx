package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/session"
)

// The offline provider only offers the edit after seeing the failed test
// paired with the shell call in the resumed request.
type resumeRepairFixture struct{ requests int }

func (f *resumeRepairFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	var body struct {
		Messages []struct {
			Role, Content string
			CallID        string                `json:"tool_call_id"`
			Calls         []struct{ ID string } `json:"tool_calls"`
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	const alias = "fx_c216cab2de2e56d547b4e6340edfc11a16bd7a07_0"
	var delta any
	finish := "tool_calls"
	tool := func(name, args string) any {
		id := fmt.Sprintf("repair%d", f.requests)
		if f.requests == 0 {
			id = alias
		}
		return map[string]any{"tool_calls": []any{map[string]any{"id": id, "index": 0, "type": "function", "function": map[string]string{"name": name, "arguments": args}}}}
	}
	switch f.requests {
	case 0:
		var original, call, result, uncertain, cancelled, abortNote bool
		shellResults := 0
		for _, m := range body.Messages {
			switch m.Role {
			case "user":
				if strings.Contains(m.Content, "<turn_aborted>") {
					abortNote = true
				}
				if m.Content == "Fix the failing test" {
					original = true
				}
			case "assistant":
				if len(m.Calls) > 0 && m.Calls[0].ID == alias {
					call = original
				}
			case "tool":
				if m.CallID == "unfinished" && strings.Contains(m.Content, "may have partly run") {
					uncertain = true
				}
				if m.CallID == "unfinished" && m.Content == "aborted by user" {
					cancelled = true
				}
				if m.CallID == alias && strings.Contains(m.Content, "want 5") {
					shellResults++
					result = call
				}
			}
		}
		wantUncertain := os.Getenv("GX_CRASH_REPAIR") == "1" || os.Getenv("GX_LEGACY_BATCH_REPAIR") == "1"
		if shellResults != 1 || !result || wantUncertain && !uncertain || !wantUncertain && !(cancelled && abortNote) {
			return nil, fmt.Errorf("resumed provider request lost the fx test failure")
		}
		delta = tool("read_file", `{"path":"add.go"}`)
	case 1:
		latest := body.Messages[len(body.Messages)-1]
		if latest.Role != "tool" || latest.CallID != "fx_call_1" {
			return nil, fmt.Errorf("new result reused the earlier shell alias")
		}
		delta = tool("edit_file", `{"path":"add.go","old_string":"return a - b","new_string":"return a + b"}`)
	case 2:
		finish = "stop"
		delta = map[string]string{"content": "Fixed Add."}
	default:
		return nil, fmt.Errorf("unexpected provider request")
	}
	f.requests++
	data, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": finish}}})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(data) + "\n\ndata: [DONE]\n\n"))}, nil
}

func TestResumeFXJournalRepairsFailingTest(t *testing.T) {
	t.Run("explicit interruption", func(t *testing.T) { repairFXJournal(t, false) })
	t.Run("crash during tool execution", func(t *testing.T) { repairFXJournal(t, true) })
}

func repairFXJournal(t *testing.T, crashed bool) {
	repo, profile := t.TempDir(), t.TempDir()
	if err := os.CopyFS(repo, os.DirFS("../../testdata/failing-test")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	runTest := func() ([]byte, error) {
		cmd := exec.Command("go", "test", "./...")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-buildvcs=false")
		return cmd.CombinedOutput()
	}
	failure, err := runTest()
	if err == nil || !bytes.Contains(failure, []byte("want 5")) {
		t.Fatalf("fixture: %s (%v)", failure, err)
	}
	const id = "repairFx1234"
	dir := filepath.Join(profile, "sessions", "v2", id)
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(failure))
	write(filepath.Join("blobs", digest), failure)
	write("lock", nil)
	var journal bytes.Buffer
	seq := 0
	line := func(fields string, args ...any) {
		seq++
		s := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,`, seq, seq) + fmt.Sprintf(fields, args...)
		fmt.Fprintf(&journal, "%s,\"crc\":\"%08x\"}\n", s, crc32.Checksum([]byte(s), crc32.MakeTable(crc32.Castagnoli)))
	}
	ws, _ := json.Marshal(repo)
	line(`"kind":"session_created","id":%q,"role":"root","host":"app","workspace":%s`, id, ws)
	line(`"kind":"set","key":"prefs","value":{"model":"fixture","provider":"chat","effort":"auto","fast_mode":false}`)
	line(`"kind":"input_accepted","id":1,"text":"Fix the failing test"`)
	line(`"kind":"turn_started","turn":1`)
	line(`"kind":"item","turn":1,"type":"user","data":{"text":"Fix the failing test","images":[]}`)
	line(`"kind":"input_delivered","id":1`)
	if crashed {
		line(`"kind":"item","turn":1,"type":"tool_running","data":{"call_id":"functions.read:0","tool_name":"shell","arguments_json":"{\"command\":\"go test ./...\"}"}`)
	}
	line(`"kind":"item","turn":1,"type":"tool_call","data":{"call_id":"functions.read:0","tool_name":"shell","arguments_json":"{\"command\":\"go test ./...\"}"}`)
	line(`"kind":"item","turn":1,"type":"tool_result","data":{"call_id":"functions.read:0","tool_name":"shell","status":"success","artifact_ref":"result-%s.txt","stored_bytes":%d,"completeness":"complete"}`, digest, len(failure))
	if crashed {
		line(`"kind":"item","turn":1,"type":"tool_running","data":{"call_id":"unfinished","tool_name":"shell","arguments_json":"{\"command\":\"echo repeated > duplicate\"}"}`)
		journal.WriteString(`{"v":1,`)
	} else {
		line(`"kind":"item","turn":1,"type":"tool_call","data":{"call_id":"unfinished","tool_name":"shell","arguments_json":"{\"command\":\"echo repeated > duplicate\"}"}`)
		line(`"kind":"item","turn":1,"type":"interruption","data":{"reason":"cancelled","files":[]}`)
		line(`"kind":"turn_interrupted","turn":1,"reason":"cancel"`)
	}
	write("log.jsonl", journal.Bytes())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	args := []string{"ask", "--resume", id, "--json", "Continue the repair"}
	if crashed {
		args = []string{"session", "resume", id}
	}
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_FX_REPAIR=1", "GX_HOME="+profile, "GX_BASE_URL=http://fixture", "GX_MODE=auto")
	if crashed {
		cmd.Env = append(cmd.Env, "GX_CRASH_REPAIR=1")
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stream, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = cmd.Stdout
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		reader := bufio.NewReader(stream)
		for !bytes.HasSuffix(output.Bytes(), []byte("Fixed Add.")) {
			b, err := reader.ReadByte()
			if err != nil {
				cmd.Wait()
				t.Fatalf("continuation: %s (%v)", output.Bytes(), err)
			}
			output.WriteByte(b)
		}
		fmt.Fprintln(input, "/exit")
		input.Close()
		io.Copy(io.Discard, reader)
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}

		detail, err := session.Inspect(profile, repo, id, 0)
		if err != nil || len(detail.History) != 1 || detail.History[0].Assistant == nil || *detail.History[0].Assistant != "Fixed Add." {
			t.Fatalf("recovered turn: %+v %v", detail, err)
		}
	} else {
		out, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(out, []byte("Fixed Add.")) {
			t.Fatalf("continuation: %s (%v)", out, err)
		}
	}
	detail, err := session.Inspect(profile, repo, id, 0)
	if err != nil || len(detail.History) == 0 || detail.History[0].Execution.Steps[0].Calls[0].ID != "functions.read:0" {
		t.Fatalf("stored shell ID changed: %v %v", detail, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "duplicate")); !os.IsNotExist(err) {
		t.Fatal("interrupted shell call ran again")
	}
	if out, err := runTest(); err != nil {
		t.Fatalf("after resume: %s (%v)", out, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "log.jsonl"))
	if err != nil || !bytes.Equal(raw, journal.Bytes()) {
		t.Fatal("fx source journal changed")
	}
}

func TestResumePartialLegacyBatchRepairsFailingTest(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	if err := os.CopyFS(repo, os.DirFS("../../testdata/failing-test")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	const id = "repairBatch1"
	dir := filepath.Join(profile, "sessions", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ws, _ := json.Marshal(repo)
	write("session.json", fmt.Sprintf(`{"schema_version":4,"id":%q,"origin_workspace_root":%s,"workspace_root":%s,"created_at_ms":1,"updated_at_ms":1,"conversation_language":"en","provider":"gateway","model":"fixture","effort":"auto","fast_mode":false,"title":"Repair","subagent_child":false}`, id, ws, ws))
	var journal strings.Builder
	for i, event := range []string{
		`{"user":{"text":"Fix the failing test","images":[]}}`,
		`{"tool_call":{"call_id":"functions.read:0","tool_name":"shell","arguments_json":"{\"command\":\"echo duplicate >> completed-count\"}"}}`,
		`{"tool_call":{"call_id":"unfinished","tool_name":"shell","arguments_json":"{\"command\":\"echo duplicate >> pending-count\"}"}}`,
		`{"tool_result":{"call_id":"functions.read:0","tool_name":"shell","status":"success","artifact_ref":"result-shell-0000000000000000-0000000000000000.txt","stored_bytes":6,"completeness":"complete","preview":"want 5"}}`,
	} {
		fmt.Fprintf(&journal, "{\"schema_version\":3,\"seq\":%d,\"timestamp_ms\":1,\"event\":%s}\n", i+1, event)
	}
	write("events.jsonl", journal.String())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--provider", "chat", "--model", "fixture", "--json", "Continue the repair")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_FX_REPAIR=1", "GX_LEGACY_BATCH_REPAIR=1", "GX_HOME="+profile, "GX_BASE_URL=http://fixture", "GX_MODE=auto")
	if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("Fixed Add.")) {
		t.Fatalf("continuation: %s (%v)", out, err)
	}
	for _, name := range []string{"completed-count", "pending-count"} {
		if _, err := os.Stat(filepath.Join(repo, name)); !os.IsNotExist(err) {
			t.Fatalf("replayed %s: %v", name, err)
		}
	}
	test := exec.Command("go", "test", "./...")
	test.Dir = repo
	test.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-buildvcs=false")
	if out, err := test.CombinedOutput(); err != nil {
		t.Fatalf("after resume: %s (%v)", out, err)
	}
}

func TestResumeFXDraftWaitsForEnter(t *testing.T) {
	repo, root := t.TempDir(), t.TempDir()
	const id = "queuedFx1234"
	dir := filepath.Join(root, "sessions", "v2", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	ws, _ := json.Marshal(repo)
	var journal bytes.Buffer
	for i, body := range []string{
		fmt.Sprintf(`"kind":"session_created","id":%q,"role":"root","host":"app","workspace":%s`, id, ws),
		`"kind":"input_accepted","id":1,"text":"read the tests"`,
		`"kind":"input_accepted","id":2,"text":"then explain"`,
	} {
		line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, body)
		fmt.Fprintf(&journal, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), crc32.MakeTable(crc32.Castagnoli)))
	}
	if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), journal.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	capture := filepath.Join(root, "captured-prompt")
	run := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "--resume", id)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+root, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_API_KEY=fixture", "GX_TEST_CAPTURE_PROMPT="+capture, "GX_TEST_FINAL_REPLY=Received.")
		return cmd
	}
	cmd := run()
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var transcript bytes.Buffer
	r := bufio.NewReader(out)
	until := func(end string) {
		t.Helper()
		for !bytes.HasSuffix(transcript.Bytes(), []byte(end)) {
			ch, err := r.ReadByte()
			if err != nil {
				t.Fatalf("waiting for %q: %v\n%s", end, err, transcript.String())
			}
			transcript.WriteByte(ch)
		}
	}
	until("gx> ")
	if !strings.Contains(transcript.String(), "read the tests\n\nthen explain") {
		t.Fatal(transcript.String())
	}
	if _, err := os.Stat(capture); !os.IsNotExist(err) {
		t.Fatal("provider contacted before Enter", err)
	}
	fmt.Fprintln(in)
	until("Received.")
	fmt.Fprintln(in, "/quit")
	in.Close()
	io.Copy(io.Discard, r)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	sent, err := os.ReadFile(capture)
	if err != nil || string(sent) != "read the tests\n\nthen explain" {
		t.Fatalf("%q %v", sent, err)
	}
	again := run()
	again.Stdin = strings.NewReader("/quit\n")
	log, err := again.CombinedOutput()
	if err != nil || bytes.Contains(log, []byte("to the composer")) {
		t.Fatalf("%v %s", err, log)
	}
}
