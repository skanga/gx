package terminal

import (
	"strconv"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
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
	rows, problems := toolTraceRows(ops)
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
	rows, _ = toolTraceRows(ops[:33])
	if rows[1].(traceCall).FailureKept || !rows[2].(traceCall).FailureKept {
		t.Fatal("incorrect failure_kept at retention boundary")
	}
	rows, _ = toolTraceRows(ops[:32])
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
	rows, problems := toolTraceRows(ops)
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
	rows, _ = toolTraceRows(ops)
	summary := rows[0].(map[string]any)
	if summary["total_ms"] != int64(209) || summary["session"].(map[string]any)["total_ms"] != nil {
		t.Fatal(summary)
	}
	rows, _ = toolTraceRows(ops[1:])
	if rows[0].(map[string]any)["session"].(map[string]any)["total_ms"] != int64(209) {
		t.Fatal(rows[0])
	}
}
