//go:build unix

package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
	"gx/sdk"
)

// Drive the JavaScript client against the Go ACP server over two OS pipes,
// using the same transport shape as the native addon and an in-memory provider.
func TestNodeEngineTurns(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	root, state := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("content from file"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := ""
	for run := 0; run < 37; run++ {
		scenario := "handoff"
		if run == 2 {
			scenario = "crash"
			helper := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInterruptedSDKProcess$")
			helper.Env = append(os.Environ(), "GX_TEST_CRASH_WORKSPACE="+root, "GX_TEST_CRASH_PROFILE="+state)
			out, err := helper.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 42 {
				t.Fatalf("expected interrupted provider request: %v %s", err, out)
			}
			data, err := os.ReadFile(filepath.Join(root, "crash-session"))
			if err != nil {
				t.Fatal(err)
			}
			id = string(data)
		}
		if run >= 3 {
			scenario = "yield"
		}
		if run == 3 {
			id = ""
		}
		if run >= 5 {
			id = ""
			state = t.TempDir()
			scenario = "checkpoint"
			if run == 6 {
				scenario = "restore"
			}
		}
		if run == 7 {
			scenario = "pressure"
		}
		if run == 17 {
			scenario = "journalSnapshot"
		}
		if run == 24 {
			scenario = "fencedWrite"
		}
		if run == 28 {
			scenario = "autoYield"
		}
		if run == 30 || run == 31 {
			scenario = []string{"compactHistory", "reopenHistory"}[run-30]
		}
		if run >= 35 {
			scenario = []string{"cancelFollowUp", "reopenFollowUp"}[run-35]
		}
		if run == 34 {
			scenario = "fencedProgress"
		}
		if run == 33 {
			scenario = "resumeDelta"
		}
		if run == 32 {
			scenario = "storedJournal"
		}
		if run == 29 {
			scenario = "restoreAutoYield"
		}
		if run == 27 {
			scenario = "fencedFile"
		}
		if run == 26 {
			scenario = "resumeWrites"
		}
		if run == 25 {
			scenario = "reopenWrites"
		}
		if run >= 21 && run <= 23 {
			scenario = []string{"journalAccepted", "journalPlaced", "journalFollowUp"}[run-21]
		}
		if run == 20 {
			scenario = "journalFull"
		}
		if run == 18 {
			scenario = "journalIntent"
		}
		if run == 19 {
			scenario = "journalResult"
		}
		if run == 16 {
			scenario = "hostTools"
		}
		if run == 14 {
			scenario = "window"
		}
		if run == 15 {
			scenario = "restoreWindow"
		}
		if run == 12 {
			scenario = "store"
		}
		if run == 13 {
			scenario = "storedRestore"
		}
		if run == 11 {
			scenario = "resize"
		}
		if run == 10 {
			scenario = "blob"
		}
		if run == 8 || run == 9 {
			scenario = "ambiguous"
			if run == 9 {
				scenario = "rerun"
			}
			stored, err := session.Open(state, root, false)
			if err != nil {
				t.Fatal(err)
			}
			id = stored.ID()
			call := model.Call{ID: "in-flight", Name: "write_file", Arguments: `{"path":"unconfirmed.txt","content":"unexpected"}`}
			if err := stored.BeginTurn(model.Message{Role: "user", Content: "Write a file.", ClientTurnID: "unfinished"}, "system", false); err != nil {
				t.Fatal(err)
			}
			if err := stored.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}); err != nil {
				t.Fatal(err)
			}
			if err := stored.Start(call, "allowed"); err != nil {
				t.Fatal(err)
			}
			if err := stored.Close(); err != nil {
				t.Fatal(err)
			}
		}
		requests := 0
		client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/v1/models" {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture","input_modalities":["text","image"]}]}`))}, nil
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			requests++
			if run == 30 || run == 31 {
				if run == 31 {
					var request struct {
						Messages []struct {
							Role    string
							Content json.RawMessage
						}
					}
					if err := json.Unmarshal(body, &request); err != nil {
						return nil, err
					}
					if !bytes.Contains(body, []byte("stored compaction notes")) {
						t.Error("reopened request lost compaction notes")
					}
					for _, msg := range request.Messages {
						if msg.Role == "assistant" && bytes.Contains(msg.Content, []byte("obsolete answer")) {
							t.Error("reopened request replayed the archived assistant turn")
						}
					}
				}
				answer := "retained answer"
				if requests == 1 {
					answer = "obsolete answer"
				}
				if bytes.Contains(body, []byte("Summarize the work")) {
					answer = "stored compaction notes"
				}
				return response(r, `{"choices":[{"delta":{"content":"`+answer+`"},"finish_reason":"stop"}]}`), nil
			}
			if run >= 21 && run <= 23 {
				if bytes.Count(body, []byte("Queued steering instruction")) != 1 || bytes.Contains(body, []byte("Discarded steering instruction")) {
					t.Errorf("%s did not deliver steering exactly once", scenario)
				}
				wantFollow := 0
				if scenario == "journalFollowUp" {
					wantFollow = 1
				}
				if bytes.Count(body, []byte("Queued follow-up instruction")) != wantFollow {
					t.Errorf("%s unexpected follow-up delivery", scenario)
				}
				return response(r, `{"choices":[{"delta":{"content":"Finished recovery."},"finish_reason":"stop"}]}`), nil
			}
			if strings.HasPrefix(scenario, "journal") {
				result := "saved lookup result"
				if scenario == "journalIntent" {
					result = "may have partly run"
				}
				for _, text := range []string{"Continue snapshot work", result, "Baseline prompt", "Finished baseline"} {
					if bytes.Count(body, []byte(text)) != 1 {
						t.Errorf("resumed request missing or repeating %q", text)
					}
				}
				if scenario == "journalSnapshot" && bytes.Contains(body, []byte("Resuming from unexpected session interruption.")) {
					t.Error("yielded turn counted as a crash")
				}
				return response(r, `{"choices":[{"delta":{"content":"Resumed on gx."},"finish_reason":"stop"}]}`), nil
			}
			if scenario == "fencedFile" || scenario == "fencedProgress" {
				return response(r, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"write","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"fenced.txt\",\"content\":\"unexpected\"}"}}]},"finish_reason":"tool_calls"}]}`), nil
			}
			if scenario == "hostTools" || scenario == "fencedWrite" || scenario == "resumeWrites" || scenario == "resumeDelta" || scenario == "autoYield" || scenario == "restoreAutoYield" {
				var req struct {
					Tools    []struct{ Function struct{ Name string } }
					Messages []struct {
						Role       string
						Content    json.RawMessage
						ToolCallID string `json:"tool_call_id"`
					}
				}
				if err := json.Unmarshal(body, &req); err != nil {
					return nil, err
				}
				if len(req.Tools) != 3 || req.Tools[0].Function.Name != "read" || req.Tools[1].Function.Name != "write" || req.Tools[2].Function.Name != "read_file" {
					t.Errorf("wrong tools: %+v", req.Tools)
				}
				if requests == 1 && scenario != "resumeWrites" && scenario != "resumeDelta" && scenario != "restoreAutoYield" {
					calls := []string{
						`{"index":0,"id":"r0","type":"function","function":{"name":"read","arguments":"{\"index\":0}"}}`,
						`{"index":1,"id":"r1","type":"function","function":{"name":"read","arguments":"{\"index\":1}"}}`,
						`{"index":2,"id":"w","type":"function","function":{"name":"write","arguments":"{}"}}`,
						`{"index":3,"id":"r3","type":"function","function":{"name":"read","arguments":"{\"index\":3}"}}`,
						`{"index":4,"id":"from-host","type":"function","function":{"name":"read_file","arguments":"{\"value\":\"7\"}"}}`,
					}
					return response(r, `{"choices":[{"delta":{"tool_calls":[`+strings.Join(calls, ",")+`]},"finish_reason":"tool_calls"}]}`), nil
				}
				var ids []string
				sawResult := false
				for _, m := range req.Messages {
					if m.Role == "tool" {
						ids = append(ids, m.ToolCallID)
						if scenario == "hostTools" && m.ToolCallID == "r3" && !bytes.Contains(m.Content, []byte("Tool read failed without a message")) {
							t.Errorf("provider received empty-error result %s", m.Content)
						}
					}
					if m.Role == "tool" && bytes.Contains(m.Content, []byte("Host saw 7")) {
						sawResult = true
					}
				}
				if strings.Join(ids, ",") != "r0,r1,w,r3,from-host" {
					t.Errorf("provider got tool result IDs %v", ids)
				}
				if scenario == "autoYield" || scenario == "restoreAutoYield" {
					if got := bytes.Count(body, []byte("data:image/png;base64,iVBOR")); got != 3 {
						t.Errorf("expected both stored occurrences and the inline image, got %d", got)
					}
				}
				if !sawResult || !bytes.Contains(body, []byte("data:image/png;base64,iVBOR")) {
					t.Error("provider request missing host text or image")
				}
				return response(r, `{"choices":[{"delta":{"content":"Done."},"finish_reason":"stop"}]}`), nil
			}
			if scenario == "ambiguous" && bytes.Count(body, []byte("may have partly run")) != 1 {
				t.Error("model did not receive exactly one uncertainty receipt")
			}
			if scenario == "window" || scenario == "restoreWindow" {
				want := 1
				if scenario == "window" && requests == 2 {
					want = 2
				}
				got := bytes.Count(body, []byte("data:image/png;base64,"))
				dropped := bytes.Contains(body, []byte("Image #1 is no longer in this session"))
				if got != want || dropped != (requests == 3 || scenario == "restoreWindow") {
					t.Errorf("%s request %d: got %d images, dropped notice %v", scenario, requests, got, dropped)
				}
			}
			if (scenario == "store" || scenario == "storedRestore" || scenario == "storedJournal") && bytes.Count(body, []byte("data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB")) != 2 {
				t.Error("expected both stored images in model history")
			}
			if scenario == "resize" {
				for _, encoded := range []string{"CAQAAAC1HAwCAAAA", "CAAAAAA6fptVAAAA"} {
					if bytes.Count(body, []byte(encoded)) != 1 {
						t.Errorf("expected one copy of resized PNG with header %s", encoded)
					}
				}
			}
			if scenario == "blob" && (!bytes.Contains(body, []byte("iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB")) || bytes.Contains(body, []byte("withdraw this"))) {
				t.Error("unexpected blob prompt payload")
			}
			if scenario == "rerun" && (bytes.Contains(body, []byte("may have partly run")) || bytes.Count(body, []byte(`"tool_call_id":"in-flight"`)) != 1) {
				t.Error("rerun must replace the original receipt with one tool result")
			}
			if scenario == "pressure" {
				if requests >= 6 {
					return response(r, `{"choices":[{"delta":{"content":"Part."},"finish_reason":"length"}],"usage":{"prompt_tokens":5,"completion_tokens":7}}`), nil
				}
				if requests == 3 || requests == 5 {
					return response(r, `{"choices":[{"delta":{"content":"Reused."},"finish_reason":"stop"}]}`), nil
				}
				if requests == 4 {
					call := `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"write","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"preview.txt\",\"content\":\"BODY\"}"}}]},"finish_reason":"tool_calls"}]}`
					return response(r, strings.Replace(call, "BODY", strings.Repeat("界", 24000), 1)), nil
				}
				delta := "data: " + `{"choices":[{"delta":{"content":"chunk界"}}]}` + "\n\n"
				finish := "data: " + `{"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
				reader, writer := io.Pipe()
				go func() {
					defer writer.Close()
					if _, err := io.WriteString(writer, strings.Repeat(delta, 400)); err != nil {
						return
					}
					if bytes.Contains(body, []byte("Wait to be cancelled.")) {
						<-r.Context().Done()
					} else {
						io.WriteString(writer, finish)
					}
				}()
				return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
			}
			if bytes.Contains(body, []byte("Guidance to withdraw.")) {
				t.Error("withdrawn instruction reached the model")
			}
			if run == 0 && requests == 2 && bytes.Count(body, []byte("Guidance to retain.")) != 1 {
				t.Error("accepted instruction must appear once")
			}
			if run == 4 && bytes.Contains(body, []byte("Resuming from unexpected session interruption.")) {
				t.Error("planned yield reported as a crash")
			}
			if run == 4 && !bytes.Contains(body, []byte("content from file")) {
				t.Error("yield lost the completed tool result")
			}
			if run == 4 && bytes.Count(body, []byte("Read note twice.")) != 1 {
				t.Error("resumed yield duplicated or lost its prompt")
			}
			if ((run == 3 || run == 4 || run == 5) && requests == 1) || (run == 0 && (requests == 1 || requests == 3)) {
				call := `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"note.txt\"}"}}]},"finish_reason":"tool_calls"}]}`
				if run == 4 {
					call = strings.Replace(call, "read1", "read2", 1)
				}
				return response(r, call), nil
			}
			if run == 0 && (requests == 4 || requests == 5) {
				chunk := "data: " + `{"choices":[{"delta":{"content":"Change course."}}]}` + "\n\n"
				if requests == 5 {
					if bytes.Count(body, []byte("Redirect now.")) != 1 || bytes.Count(body, []byte("Change course.")) != 1 {
						t.Error("missing or duplicated steer or interrupted text")
					}
					// A tool announcement protects the rest of this stream until handoff.
					chunk = "data: " + `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"protected","type":"function","function":{"name":"read_file","arguments":""}}]}}]}` + "\n\ndata: " + `{"choices":[{"delta":{"content":"Waiting."}}]}` + "\n\n"
				}
				reader, writer := io.Pipe()
				go func() {
					defer writer.Close()
					io.WriteString(writer, chunk)
					<-r.Context().Done()
				}()
				return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
			}
			if run == 1 {
				if bytes.Count(body, []byte("Guidance across handoff.")) != 1 {
					t.Error("resumed request missing pending guidance")
				}
				for i, text := range []string{"live first", "live second", "stored first", "stored second"} {
					want := 0
					if requests >= i+2 {
						want = 1
					}
					if got := bytes.Count(body, []byte(text)); got != want {
						t.Errorf("request %d: %q appears %d times, want %d", requests, text, got, want)
					}
				}
			}
			if run == 1 && bytes.Count(body, []byte("Read note.txt again and report.")) != 1 {
				t.Error("resumed request must contain the pending prompt exactly once")
			}
			if run == 2 && bytes.Count(body, []byte("Recover after exit.")) != 1 {
				t.Error("crashed prompt must appear exactly once")
			}
			if run == 5 && requests == 2 {
				return response(r, `{"choices":[{"delta":{"reasoning_content":"signed-fixture-context","content":"Checked."},"finish_reason":"stop"}]}`), nil
			}
			if run == 6 {
				for _, part := range []string{"Remember this image.", "Flat resource contents.", "Checked.", "iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB", "Recall the image.", "content from file", "signed-fixture-context"} {
					if bytes.Count(body, []byte(part)) != 1 {
						t.Errorf("restored request missing or repeating %q", part)
					}
				}
			}
			if run < 5 && run != 2 && !bytes.Contains(body, []byte("content from file")) {
				t.Error("tool result missing from conversation")
			}
			if run == 2 {
				return response(r, `{"choices":[{"delta":{"content":"[context] Checked."},"finish_reason":"stop"}]}`), nil
			}
			return response(r, `{"choices":[{"delta":{"content":"Checked."},"finish_reason":"stop"}]}`), nil
		})}
		input, childWrite, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		childRead, output, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, node, "testdata/session.mjs", root, id, scenario)
		cmd.ExtraFiles = []*os.File{childRead, childWrite}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		childRead.Close()
		childWrite.Close()
		opts := sdk.Options{Workspace: root, StateDir: state, Model: "fixture", APIKey: "fixture", HTTPClient: client}
		reads := 0
		if scenario == "storedRestore" || scenario == "restoreWindow" || scenario == "storedJournal" || scenario == "restoreAutoYield" {
			opts.ReadCheckpointImage = func(name string) ([]byte, error) {
				reads++
				return os.ReadFile(filepath.Join(root, name))
			}
		}
		err = sdk.ServeACP(ctx, input, output, opts)
		if (scenario == "storedRestore" || scenario == "restoreWindow" || scenario == "storedJournal" || scenario == "restoreAutoYield") && reads != 1 {
			t.Errorf("%s required %d image reads, expected one", scenario, reads)
		}
		input.Close()
		output.Close()
		if childErr := cmd.Wait(); childErr != nil {
			t.Fatalf("node: %v: %s", childErr, stderr.String())
		}
		if err != nil {
			t.Fatal(err)
		}
		if (run == 3 && requests != 1) || (run == 4 && requests != 2) {
			t.Fatalf("yield scenario %d: got %d requests", run, requests)
		}
		if (run == 5 && requests != 2) || (run == 6 && requests != 1) {
			t.Fatalf("checkpoint scenario %d made %d requests", run, requests)
		}
		if run == 14 && requests != 3 {
			t.Fatalf("window made %d model requests", requests)
		}
		if (run == 25 || run == 36) && requests != 0 {
			t.Fatal("reopened a finished turn twice")
		}
		if run == 16 && requests != 2 {
			t.Fatalf("host tool turn made %d requests", requests)
		}
		if run >= 8 && run < 35 && run != 14 && run != 16 && run != 25 && run != 30 && requests != 1 {
			t.Fatalf("%s made %d model requests", scenario, requests)
		}
		if run == 7 && requests != 8 {
			t.Fatalf("output pressure scenario made %d requests", requests)
		}
		if run == 0 && requests != 5 {
			t.Fatalf("stream steering made %d requests", requests)
		}
		if run == 1 && requests != 5 {
			t.Fatalf("recovery and four follow-ups made %d requests", requests)
		}
		got := strings.TrimSpace(stdout.String())
		if got == "" || (id != "" && id != got) {
			t.Fatalf("session ID mismatch: %q", got)
		}
		id = got
	}
}

// The helper exits from inside the provider request, while the session writer
// and active turn are still open. The parent reopens the profile from Node.
func TestInterruptedSDKProcess(t *testing.T) {
	root := os.Getenv("GX_TEST_CRASH_WORKSPACE")
	if root == "" {
		t.Skip("subprocess helper")
	}
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			os.Exit(42)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
	})}
	engine, err := sdk.Open(sdk.Options{Workspace: root, StateDir: os.Getenv("GX_TEST_CRASH_PROFILE"), Model: "fixture", APIKey: "fixture", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := os.WriteFile(filepath.Join(root, "crash-session"), []byte(engine.ID()), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = engine.Prompt(context.Background(), "Recover after exit.")
	t.Fatalf("expected provider request: %v", err)
}

// Exercise the public Node agent with independent Go workers and a deterministic model.
func TestDurableNodeWorkers(t *testing.T) {
	for _, mode := range []string{"yield", "cutoff", "rerun", "image-stream", "image-tool", "cancel-stream", "cancel-tool"} {
		t.Run(mode, func(t *testing.T) { testDurableWorkerHandoff(t, mode) })
	}
}

func testDurableWorkerHandoff(t *testing.T, mode string) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	root := t.TempDir()
	addon := filepath.Join(root, "pipes.cjs")
	if err := os.WriteFile(addon, []byte("let fd = 3; exports.openCore = () => Array.from({length: 4}, () => fd++);"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/durable-workers.mjs", root, addon, mode)
	type worker struct{ input, output, queries, replies *os.File }
	var workers []worker
	for range 6 {
		ends := make([]*os.File, 4)
		for i := range ends {
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			local, remote := write, read
			if i%2 == 1 {
				local, remote = read, write
			}
			ends[i] = local
			cmd.ExtraFiles = append(cmd.ExtraFiles, remote)
		}
		workers = append(workers, worker{ends[1], ends[0], ends[2], ends[3]})
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	var mu sync.Mutex
	var bodies []string
	done := make(chan struct{}, len(workers))
	for _, w := range workers {
		go func() {
			defer func() { w.input.Close(); w.output.Close(); w.queries.Close(); w.replies.Close(); done <- struct{}{} }()
			client := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				if req.Method == http.MethodGet {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture","input_modalities":["text","image"]}]}`))}, nil
				}
				mu.Lock()
				bodies = append(bodies, string(body))
				index := len(bodies)
				mu.Unlock()
				if strings.HasPrefix(mode, "cancel-") && index > 1 {
					return response(req, `{"choices":[{"delta":{"content":"Continued."},"finish_reason":"stop"}]}`), nil
				}
				if (mode == "image-stream" || mode == "cancel-stream") && index == 1 {
					reader, writer := io.Pipe()
					go func() {
						defer writer.Close()
						if mode == "cancel-stream" {
							io.WriteString(writer, "data: "+`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"held","type":"function","function":{"name":"remember","arguments":"{"}}]}}]}`+"\n\n")
						}
						io.WriteString(writer, "data: "+`{"choices":[{"delta":{"content":"Streaming."}}]}`+"\n\n")
						<-req.Context().Done()
					}()
					return &http.Response{Request: req, StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
				}
				if strings.HasPrefix(mode, "image-") && index > 1 {
					return response(req, `{"choices":[{"delta":{"content":"Seen."},"finish_reason":"stop"}]}`), nil
				}
				if !bytes.Contains(body, []byte("Stored marker.")) && !bytes.Contains(body, []byte("may have partly run")) {
					return response(req, `{"choices":[{"delta":{"content":"Working. ","tool_calls":[{"index":0,"id":"marker","type":"function","function":{"name":"remember","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`), nil
				}
				return response(req, `{"choices":[{"delta":{"content":"Recorded."},"finish_reason":"stop"}]}`), nil
			})}
			_ = sdk.ServeACP(ctx, w.input, w.output, sdk.Options{Workspace: root, StateDir: root, Model: "fixture", APIKey: "fixture", HTTPClient: client})
		}()
	}
	err = cmd.Wait()
	for range workers {
		<-done
	}
	if err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if strings.HasPrefix(mode, "cancel-") {
		if len(bodies) != 3 || strings.Count(bodies[1], "After cancellation.") != 1 || strings.Count(bodies[2], "After cancellation.") != 1 || !strings.Contains(bodies[2], "After reopening.") {
			t.Fatalf("expected one recovered steer and successful reload, got %d requests", len(bodies))
		}
		return
	}
	if strings.HasPrefix(mode, "image-") {
		if len(bodies) != 2 || !strings.Contains(bodies[1], "Review this.") || strings.Count(bodies[1], "data:image/png;base64,") != 1 {
			t.Fatalf("expected image in its own turn, got %d requests", len(bodies))
		}
		if mode == "image-tool" && strings.Count(bodies[1], "Keep it small.") != 1 {
			t.Error("steer after image missing or duplicated")
		}
		if mode == "image-tool" && !strings.Contains(bodies[1], "Stored marker.") {
			t.Error("handoff lost completed tool result")
		}
		return
	}
	if len(bodies) == 3 && mode == "cutoff" && !strings.Contains(bodies[1], "may have partly run") {
		t.Fatal("resumed model request lacks an uncertain tool result")
	}
	if len(bodies) != 3 || !strings.Contains(bodies[2], "First durable prompt.") || !strings.Contains(bodies[2], "Recorded.") || !strings.Contains(bodies[2], "Remember my earlier turn.") {
		t.Fatalf("expected three model calls and restored conversation, got %d", len(bodies))
	}
}
