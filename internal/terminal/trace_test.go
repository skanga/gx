package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestToolTraceFailureRetention(t *testing.T) {
	var ops []session.Operation
	add := func(status string) {
		ops = append(ops, session.Operation{Status: status, Call: model.Call{ID: strconv.Itoa(len(ops)), Name: "read_file"}})
	}
	for range 33 {
		add("error")
	}
	for range 64 {
		add("completed")
	}
	add("started")
	rows, problems := traceRowsForTest(ops)
	summary := rows[0].(map[string]any)
	if len(rows) != 1+64+32 || len(problems) != 5 || summary["complete"] != false || summary["failed_complete"] != false || summary["failed_retained"] != 32 {
		t.Fatalf("summary %v, rows %d, problems %d", summary, len(rows), len(problems))
	}
	sessionCounts := summary["session"].(map[string]any)
	if sessionCounts["calls"] != 97 || sessionCounts["outcomes"].(map[string]int)["tool_failed"] != 33 || summary["outcomes"].(map[string]int)["succeeded"] != 64 {
		t.Fatal(summary)
	}
	for i, v := range rows[1:65] {
		r := v.(traceCall)
		if r.Type != "tool_call" || r.ID != strconv.Itoa(33+i) || r.FailureKept {
			t.Fatal(r)
		}
	}
	for i, v := range rows[65:] {
		r := v.(traceCall)
		if r.Type != "failed_tool_call" || r.ID != strconv.Itoa(1+i) {
			t.Fatal(r)
		}
	}
	for i, v := range problems {
		r := v.(map[string]any)["call"].(traceCall)
		if r.ID != strconv.Itoa(32-i) {
			t.Fatal(r)
		}
	}
	rows, _ = traceRowsForTest(ops[:33])
	if rows[1].(traceCall).FailureKept || !rows[2].(traceCall).FailureKept {
		t.Fatal("incorrect failure_kept at retention boundary")
	}
	rows, _ = traceRowsForTest(ops[:32])
	summary = rows[0].(map[string]any)
	if summary["failed_complete"] != true || summary["complete"] != true {
		t.Fatal(summary)
	}
}

func TestToolTraceExcerpts(t *testing.T) {
	op := session.Operation{Call: model.Call{Name: "shell", Arguments: `{"command":"exit 2","api_key":"SECRET VALUE"}`}, Result: "failed with PASSWORD=hidden here\n" + strings.Repeat("z", 9000) + "\nOUTPUT_TAIL"}
	row := traceCall{Outcome: "command_failed"}.withPayload(&op, true)
	if row.Args != `{"command":"exit 2","api_key":"[redacted]"}` || row.ResultTail != "\nOUTPUT_TAIL" || row.ResultBytes != len(op.Result) || row.ResultOmitted != len(op.Result)-4096-len(row.ResultTail) || strings.Contains(row.Result, "hidden") {
		t.Fatal(row)
	}
	op.Call.Name = "web_fetch"
	if row := (traceCall{}).withPayload(&op, true); row != (traceCall{}) {
		t.Fatal(row)
	}
	op.Call.Name = "read_file"
	op.Result = "<path>README.md</path>\n<content>\n:\n" + strings.Repeat("é", 110) + "\nprivate second line\n</content>"
	row = traceCall{Outcome: "succeeded"}.withPayload(&op, false)
	if row.ResultPreview != strings.Repeat("é", 90) || row.Result != "" {
		t.Fatal(row)
	}
}

func TestTraceMasksCredentialsAcrossCutsAndLineBreaks(t *testing.T) {
	for _, s := range []string{
		"sk-ant-api03-ABCD" + strings.Repeat("A", 9000) + `\nLIVEQTAIL ok`,
		"Authorization: Bearer ABCDEF\r\n   LIVEQTAIL ok",
		"PASSWORD='quoted LIVEQTAIL value'",
		`{"command":"PASSWORD=\"first LIVEQTAIL\" exec"}`,
		"API_KEY=FIRST\nAPI_KEY='LIVEQTAIL'",
		"https://user:LIVEQTAIL@example.test/",
		"https://example.test/signed?a=1&%73ig=LIVEQTAIL",
		"DATABASE_PASSWORD_OLD=LIVEQTAIL",
		"ACCESS_KEY=LIVEQTAIL",
	} {
		e := toolExcerpt(s, 8192, true)
		if strings.Contains(e.head+e.tail, "LIVEQ") || strings.Contains(e.head+e.tail, "AAAA") || !strings.Contains(e.head, "[redacted]") {
			t.Errorf("bad masking: %q %q", e.head, e.tail)
		}
	}
}

func TestToolTraceTiming(t *testing.T) {
	ops := []session.Operation{
		{Status: "completed"}, // Imported before gx recorded times.
		{Status: "error", StartedAtMS: 1700000000123, FinishedAtMS: 1700000000143},
	}
	rows, problems := traceRowsForTest(ops)
	row := rows[2].(traceCall)
	if row.At != "2023-11-14T22:13:20.123Z" || row.AtMS != ops[1].StartedAtMS || row.DurationMS == nil || *row.DurationMS != 20 {
		t.Fatal(row)
	}
	row.Type = ""
	row.FailureKept = false
	if problem := problems[0].(map[string]any)["call"].(traceCall); problem != row {
		t.Fatal(problem)
	}
	if rows[0].(map[string]any)["total_ms"] != nil || rows[1].(traceCall).DurationMS != nil {
		t.Fatal("reported unknown timings")
	}
	for range 63 {
		ops = append(ops, session.Operation{Status: "completed", StartedAtMS: 100, FinishedAtMS: 103})
	}
	rows, _ = traceRowsForTest(ops)
	summary := rows[0].(map[string]any)
	if summary["total_ms"] != int64(209) || summary["session"].(map[string]any)["total_ms"] != nil {
		t.Fatal(summary)
	}
	rows, _ = traceRowsForTest(ops[1:])
	if rows[0].(map[string]any)["session"].(map[string]any)["total_ms"] != int64(209) {
		t.Fatal(rows[0])
	}
}

func traceRowsForTest(ops []session.Operation) ([]any, []any) {
	records := make([]session.TraceOperation, len(ops))
	for i, op := range ops {
		records[i].Operation = op
	}
	return toolTraceRows(session.TraceHistory{Operations: records})
}

func TestSavedTraceAttributesCallsAcrossAgents(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	parent, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	nested, err := child.OpenChild("reader")
	if err != nil {
		t.Fatal(err)
	}
	defer nested.Close()
	for _, s := range []*session.Session{parent, child, nested} {
		call := model.Call{ID: "same-provider-id", Name: "read_file"}
		if err := s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Start(call, "allowed"); err != nil {
			t.Fatal(err)
		}
		if err := s.Finish(call.ID, "error", "file missing", nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(s *session.Session) {
		t.Helper()
		path, err := writeTrace("test", nil, renderStats{}, agent.ReviewCounts{}, nil, nil, nil, s.ToolTraceHistory(), s.TitleReport(true))
		if err != nil {
			t.Fatal(err)
		}
		defer os.Remove(path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"tool_call", "failed_tool_call", "problem"} {
			seen := map[string]int{}
			for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
				var row struct {
					Type string `json:"type"`
					Kind string `json:"kind"`
					traceCall
					Call traceCall
				}
				if err := json.Unmarshal(line, &row); err != nil {
					t.Fatal(err)
				}
				if row.Type != kind || kind == "problem" && row.Kind != "tool_call" {
					continue
				}
				call := row.traceCall
				if kind == "problem" {
					call = row.Call
				}
				if call.ID != "same-provider-id" {
					t.Fatal(call)
				}
				if call.SubagentID == 0 && call.Source != "parent" || call.SubagentID != 0 && call.Source != "subagent" {
					t.Fatal(call)
				}
				seen[call.SubagentSession] = call.SubagentID
			}
			if !maps.Equal(seen, map[string]int{"": 0, child.ID(): 1, nested.ID(): 2}) {
				t.Fatal(kind, seen)
			}
		}
	}
	check(parent)
	if err = parent.ArchiveChild("reviewer"); err != nil {
		t.Fatal(err)
	}
	if err = parent.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := session.Open(root, repo, true)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	check(resumed)
}

func TestUnsavedChildTraceAfterClose(t *testing.T) {
	parent := session.NewEphemeral(t.TempDir())
	defer parent.Close()
	child, err := parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	call := model.Call{ID: "mem", Name: "read_file"}
	if err = child.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}); err != nil {
		t.Fatal(err)
	}
	if err = child.Skip(call, "denied", "declined"); err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	if err = parent.ArchiveChild("reviewer"); err != nil {
		t.Fatal(err)
	}
	history := parent.ToolTraceHistory()
	ops, missing := history.Operations, history.UnavailableChildren
	if missing != 0 || len(ops) != 1 || ops[0].SubagentSession != child.ID() {
		t.Fatal(ops, missing)
	}
}

func TestTraceHostedWebSearchStatusOnly(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	defer s.Close()
	var parts []json.RawMessage
	for i := 0; i < 62; i++ {
		parts = append(parts, json.RawMessage(fmt.Sprintf(`{"type":"tool-call","providerExecuted":true,"toolCallId":"old%d","toolName":"exa_search","input":{}}`, i)))
	}
	for _, p := range []string{
		`{"type":"tool-call","providerExecuted":true,"toolCallId":"secret-one","toolName":"exa_search","input":{"query":"private query"}}`,
		`{"type":"tool-call","providerExecuted":true,"toolCallId":"secret-two","toolName":"parallel_search","input":{}}`,
		`{"type":"tool-call","providerExecuted":true,"toolCallId":"secret-three","toolName":"perplexity_search","input":{}}`,
		`{"type":"tool-result","toolCallId":"secret-two","toolName":"parallel_search","output":{"type":"json","value":{"error":{"type":"tool_execution_failed"}}}}`,
		`{"type":"tool-result","toolCallId":"secret-one","toolName":"exa_search","output":{"type":"json","value":{"results":["private result"]}}}`,
	} {
		parts = append(parts, json.RawMessage(p))
	}
	if err := s.Append(model.Message{Role: "assistant", Gateway: &model.GatewayReplay{Parts: parts}}); err != nil {
		t.Fatal(err)
	}
	rows, _ := toolTraceRows(s.ToolTraceHistory())
	summary := rows[0].(map[string]any)
	if summary["retained"] != 0 || summary["web_search_retained"] != 64 || len(rows) != 65 {
		t.Fatal(summary, len(rows))
	}
	for i, row := range rows[1:] {
		want := "pending"
		switch i {
		case 61:
			want = "ok"
		case 62:
			want = "err"
		}
		if got := row.(map[string]string); !maps.Equal(got, map[string]string{"type": "web_search_call", "status": want}) {
			t.Fatal(i, got)
		}
	}
}

func TestTraceGrantScopesAndSearchNames(t *testing.T) {
	dir := t.TempDir()
	w, err := workspace.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	const command = "curl -H 'Authorization: Bearer TraceGrantBearer1234567890abcdef' -H 'x-api-key: sk-ant-api03-TraceGrantKey1234567890abcdef' https://example.com"
	args, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	action, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: string(args)})
	if err != nil {
		t.Fatal(err)
	}
	grants := []permissions.Grant{permissions.Offer(dir, &workspace.Action{Call: model.Call{Name: "exa_search"}, Target: "*"}), permissions.Offer(dir, action)}
	review := agent.ReviewTrace{Tool: "parallel_search"}
	history := session.TraceHistory{Operations: []session.TraceOperation{{Operation: session.Operation{Call: model.Call{Name: "perplexity_search"}, Status: "error"}}}}
	path, err := writeTrace("test", nil, renderStats{}, agent.ReviewCounts{}, []agent.ReviewTrace{review}, nil, grants, history, session.TitleReport{})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"TraceGrantBearer", "TraceGrantKey", "exa_search", "parallel_search", "perplexity_search"} {
		if bytes.Contains(data, []byte(s)) {
			t.Fatalf("report contains %q", s)
		}
	}
	want := []string{"*", "curl -H 'Authorization: [redacted]' -H 'x-api-key: [redacted]' https://example.com"}
	var targets []string
	var count int
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var row struct {
			Type, Target, Tool string
			Grants             int
		}
		if err = json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		switch row.Type {
		case "permissions":
			count = row.Grants
		case "permission_grant":
			targets = append(targets, row.Target)
		case "auto_review":
			if row.Tool != "web_search" {
				t.Fatal(row)
			}
		}
	}
	if count != 2 || !slices.Equal(targets, want) {
		t.Fatalf("grants %d, targets %q", count, targets)
	}
}

func TestTraceInterruptedTurnAfterResume(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	require := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	require(s.Append(model.Message{Role: "user", Content: "inspect"}))
	for i, name := range []string{"read_file", "parallel_search", "exa_search"} {
		c := model.Call{ID: strconv.Itoa(i), Name: name, Arguments: "{}"}
		if i == 2 {
			c.Arguments = `{"command":"PASSWORD=trace-secret make","pad":"` + strings.Repeat("x", 1200) + `"}`
		}
		require(s.Append(model.Message{Role: "assistant", Calls: []model.Call{c}}))
		require(s.Start(c, "allowed"))
		if i < 2 {
			require(s.Finish(c.ID, "completed", "ok", nil))
		} else {
			require(s.Finish(c.ID, "cancelled", "Interrupted", nil))
		}
	}
	require(s.MarkInterrupted(""))
	require(s.Close())
	resumed, err := session.Open(root, repo, true)
	require(err)
	defer resumed.Close()
	path, err := writeTrace("test", nil, renderStats{}, agent.ReviewCounts{}, nil, nil, nil, resumed.ToolTraceHistory(), resumed.TitleReport(true))
	require(err)
	defer os.Remove(path)
	data, err := os.ReadFile(path)
	require(err)
	var count int
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var row map[string]any
		require(json.Unmarshal(line, &row))
		if row["type"] == "interrupted_turn" {
			count++
			if row["in_flight_tool"] != "web_search" || row["in_flight_args_bytes"].(float64) <= 1200 || !strings.HasPrefix(row["in_flight_args"].(string), `{"command":"PASSWORD=[redacted] make"`) || fmt.Sprint(row["completed_tools"]) != "[read_file web_search]" {
				t.Fatal(row)
			}
		}
		if row["type"] == "problem" && row["kind"] == "interrupted_turn" {
			count++
			if row["in_flight_tool"] != "web_search" || row["completed_tools"] != float64(2) || row["in_flight_args"] != nil {
				t.Fatal(row)
			}
		}
	}
	if count != 2 || bytes.Contains(data, []byte("trace-secret")) {
		t.Fatal("missing interruption details or unmasked arguments")
	}
	require(resumed.Append(model.Message{Role: "user", Content: "finish"}))
	require(resumed.Append(model.Message{Role: "assistant", Content: "done"}))
	if resumed.ToolTraceHistory().Interrupted != nil {
		t.Fatal("stale interruption after completed turn")
	}
}
