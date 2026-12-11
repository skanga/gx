package terminal

import (
	"strconv"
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
