package terminal

import (
	"fmt"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
)

func TestSavedOutputSources(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	term := Terminal{Agent: &agent.Agent{Session: s}, raw: true}
	record := func(c model.Call, text string) {
		t.Helper()
		if err := s.Start(c, "auto"); err != nil {
			t.Fatal(err)
		}
		if err := s.Finish(c.ID, "completed", text, nil); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id, handle, query string) model.Call {
		return model.Call{ID: id, Name: "read_tool_result", Arguments: fmt.Sprintf(`{"request":{"handle":%q,"query":%q}}`, handle, query)}
	}
	record(model.Call{ID: "first", Name: "read_file", Arguments: `{"path":"docs/SKILL.md"}`}, "first body")
	record(model.Call{ID: "second", Name: "read_file", Arguments: `{"path":"docs/rules.md"}`}, "second body")
	a, b := session.ResultHandle("first body"), session.ResultHandle("second body")
	earlier := read("range", a, "")
	record(earlier, "first")
	record(model.Call{ID: "later", Name: "read_file", Arguments: `{"path":"docs/other.md"}`}, "first body")
	for _, call := range []model.Call{earlier, read("range2", b, ""), read("q1", b, "alpha"), read("q2", b, "beta"), read("q3", b, "gamma")} {
		row := term.describeSavedOutput(call)
		term.group.addSavedOutput(row, "completed", "")
	}
	for _, q := range []string{"alpha", "beta", "gamma"} {
		if !term.previewTool("read_tool_result", read("preview", b, q).Arguments) {
			t.Fatal(q)
		}
	}
	if got := term.progress.preview; got != `Searching rules.md output for "alpha", "beta", "gamma"` {
		t.Fatal(got)
	}
	term.previewTool("", "")
	if term.progress.preview != "" || len(term.progress.previewQueries) > 0 {
		t.Fatal("preview survived end of stream")
	}
	got := term.group.text(false)
	if !strings.Contains(got, "Read more output from SKILL.md, rules.md") || !strings.Contains(got, `Searched rules.md output for "alpha", "beta", "gamma"`) || strings.Contains(got, "result-") {
		t.Fatal(got)
	}
	record(model.Call{ID: "cmd", Name: "shell", Arguments: `{"command":"cat source.txt"}`}, `{"state":"completed","output":"abc","exit_code":0}`)
	cmd := session.ShellOutputHandle("abc")
	if got := term.describeSavedOutput(read("query", cmd, "match")).label(true); got != `Searching cat source.txt output for "match"` {
		t.Fatal(got)
	}
	if got := term.describeSavedOutput(read("more", cmd, "")).label(false); got != "Read more output from cat source.txt" {
		t.Fatal(got)
	}
}

func TestFullTranscriptSavedOutputNames(t *testing.T) {
	const command = "gh api repos/example/repo/git/trees/HEAD?recursive=1 --jq '.tree[] | .path'"
	ops := []session.Operation{
		{Call: model.Call{ID: "read", Name: "read_file"}, Target: "/repo/docs/reference.md", Status: "completed", Result: "notes"},
		{Call: model.Call{ID: "run", Name: "shell", Arguments: fmt.Sprintf(`{"command":%q}`, command)}, Status: "completed", Result: `{"output":"list"}`},
	}
	var messages []model.Message
	for _, tc := range []struct{ id, handle string }{{"alpha", session.ResultHandle("notes")}, {"beta", session.ResultHandle("notes")}, {"blob", session.ShellOutputHandle("list")}} {
		call := model.Call{ID: tc.id, Name: "read_tool_result", Arguments: fmt.Sprintf(`{"handle":%q,"query":%q}`, tc.handle, tc.id)}
		ops = append(ops, session.Operation{Call: call, Status: "completed"})
		messages = append(messages, model.Message{Role: "tool", ToolCallID: tc.id, Content: "matched"})
	}
	var rows []string
	for _, entry := range transcriptEntries(messages, ops) {
		rows = append(rows, entry.text)
	}
	got := strings.Join(rows, "\n")
	for _, want := range []string{`Searched /repo/docs/reference.md output for "alpha"`, `Searched /repo/docs/reference.md output for "beta"`, "Searched " + command + ` output for "blob"`} {
		if !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
}
