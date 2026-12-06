package terminal

import (
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestTurnRecapCountsWork(t *testing.T) {
	r := turnRecap{}
	op := func(name, args, status string) session.Operation {
		return session.Operation{Call: model.Call{Name: name, Arguments: args}, Status: status}
	}
	for _, s := range []session.Operation{
		op("shell", `{"command":"echo no"}`, "denied"),
		op("shell", `{"action":"run"}`, "error"),
		op("shell", `{"action":"stop","session_id":"term_1"}`, "completed"),
		op("shell", `{"request":{"session_id":"term_1","action":"interact"}}`, "completed"),
		op("read_file", `{"path":"missing"}`, "error"),
	} {
		r.observe(s)
	}
	if got := r.prefix(); got != "" {
		t.Fatal(got)
	}
	for _, path := range []string{"README", "README", "go.mod"} {
		r.observe(op("read_file", `{"path":"`+path+`"}`, "completed"))
	}
	if got := r.prefix(); got != "Explored 2 files · " {
		t.Fatal(got)
	}
	r.observe(op("shell", `{"request":{"command":"false"}}`, "completed"))
	if got := r.prefix(); got != "Ran 1 command · " {
		t.Fatal(got)
	}
	for _, path := range []string{"code", "./code"} {
		edit := op("edit_file", "", "completed")
		edit.Target = "/repo/code"
		edit.Edit = &model.Edit{Path: path, Before: "a\n", After: "b\n"}
		r.observe(edit)
	}
	if got := r.prefix(); got != "1 file changed +2 -2 · ran 1 command · " {
		t.Fatal(got)
	}
}
