package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
)

func TestSavedQuestionDenySkipsOnlyMatchingQuestion(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	ctx := context.Background()
	blocked := model.Call{ID: "blocked", Name: "ask_user_question",
		Arguments: `{"questions":[{"question":"Which file?","options":[{"label":"One"},{"label":"Two"}]}]}`}
	changed := model.Call{ID: "changed", Name: blocked.Name, Arguments: strings.Replace(blocked.Arguments, "Which file?", "Which directory?", 1)}
	action, err := a.Workspace.Prepare(ctx, blocked)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := permissions.ExactActionKey(action)
	change, err := a.Session.PrepareRule(key, blocked.Name, "deny")
	if err != nil {
		t.Fatal(err)
	}
	if err := change.Apply(); err != nil {
		t.Fatal(err)
	}
	shown := 0
	a.AskQuestions = func(_ context.Context, questions []Question) ([]string, error) {
		shown++
		if len(questions) != 1 || questions[0].Text != "Which directory?" {
			t.Fatalf("unexpected question: %+v", questions)
		}
		return []string{"Two"}, nil
	}
	a.Provider = scripted(t, []model.Call{blocked, changed}, nil)
	if err := a.Run(ctx, "Ask both questions."); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if shown != 1 || len(ops) != 2 || ops[0].Status != "denied" || !strings.Contains(ops[0].Result, "policy_denied") || !strings.Contains(ops[1].Result, "Two") {
		t.Fatalf("shown %d, operations %+v", shown, ops)
	}
}

func TestQuestionValidation(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"{}", "missing required array \"questions\""},
		{"{\"questions\":{}}", "\"questions\" must be an array"},
		{"{\"questions\":[]}", "provide 1 to 20 questions"},
		{"{\"questions\":[1]}", "question 1: must be an object with a \"question\" and \"options\""},
		{"{\"questions\":[{}]}", "question 1: requires a \"question\" string"},
		{"{\"questions\":[{\"question\":1}]}", "question 1: \"question\" must be a string"},
		{"{\"questions\":[{\"question\":\"  \",\"options\":[]}]}", "question 1: question text must not be empty"},
		{"{\"questions\":[{\"question\":\"Q?\"}]}", "question 1: requires an \"options\" array"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":1}]}", "question 1: \"options\" must be an array"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[]}]}", "question 1: provide 2 to 6 options"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[1,2]}]}", "question 1, option 1: must be an object with a \"label\""},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{},{}]}]}", "question 1, option 1: requires a \"label\" string"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{\"label\":1},{\"label\":\"No\"}]}]}", "question 1, option 1: \"label\" must be a string"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{\"label\":\"\"},{\"label\":\"No\"}]}]}", "question 1, option 1: label must not be empty"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{\"label\":\"Yes\"},{\"label\":\" yes \"}]}]}", "question 1, option 2: label repeats an earlier option; labels must be unique within a question"},
	} {
		var args map[string]any
		_ = json.Unmarshal([]byte(tc.raw), &args)
		_, err := parseQuestions(args)
		if err == nil || err.Error() != tc.want {
			t.Errorf("input %s: got %v, want %s", tc.raw, err, tc.want)
		}
	}
}

func TestQuestionTextAndCompositeArrays(t *testing.T) {
	rawOptions := `[{"label":"Other"},{"label":" Yes\n now ","description":" run\u0007\tnow\n\n    next " }]`
	encoded, _ := json.Marshal([]map[string]string{{"question": " 日\t本\r\nConfirm\u202e? ", "options": rawOptions}})
	batch, err := parseQuestions(map[string]any{"questions": string(encoded)})
	if err != nil {
		t.Fatal(err)
	}
	q := batch[0]
	if q.Text != "日  本\nConfirm\\u{202e}?" || len(q.Options) != 1 || q.Options[0].Label != "Yes now" || q.Options[0].Description != "run\\x07 now\n    next" {
		t.Fatalf("%#v", q)
	}
	for _, n := range []int{20, 21} {
		raw := "[" + strings.TrimSuffix(strings.Repeat(`{"question":"Q","options":[{"label":"A"},{"label":"B"}]},`, n), ",") + "]"
		batch, err := parseQuestions(map[string]any{"questions": raw})
		if n == 20 && (err != nil || len(batch) != 20) || n == 21 && err == nil {
			t.Fatalf("%d: %v", n, err)
		}
	}
}

func TestNestedQuestionReachesOnlyImmediateParent(t *testing.T) {
	root, _ := newTestAgent(t, "full-access")
	lead, err := root.Session.OpenChild("lead")
	if err != nil {
		t.Fatal(err)
	}
	defer lead.Close()
	helper, err := lead.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	defer helper.Close()
	parent := &Agent{Session: lead, parentAgent: root, agentName: "lead"}
	child := &Agent{Session: helper, parentAgent: parent, agentName: "helper"}
	ctx := context.Background()

	questions := []Question{{Text: "Which package?", Options: []QuestionOption{{"CLI", "The terminal"}, {"SDK", ""}}}, {Text: "Which OS?", Options: []QuestionOption{{"Linux", ""}, {"Windows", ""}}}}
	if receipt := child.askParent(ctx, questions); !strings.Contains(receipt, "sent your question") {
		t.Fatal(receipt)
	}
	mail := lead.PendingChildReports()
	if len(mail) != 1 || len(root.Session.PendingChildReports()) != 0 {
		t.Fatal("unexpected question route", mail)
	}
	var frame struct{ Agent, Message string }
	if err := json.Unmarshal([]byte(strings.TrimPrefix(mail[0], session.ChildMessageHeader)), &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Agent != "helper" || !strings.Contains(frame.Message, "1. Which package?\n   - CLI: The terminal\n   - SDK\n\n2. Which OS?\n   - Linux\n   - Windows") {
		t.Fatal(frame)
	}
	large := []Question{{Text: strings.Repeat("é", maxChildMessageBytes/2)}}
	if receipt := child.askParent(ctx, large); !strings.Contains(receipt, "too long") || len(lead.PendingChildReports()) != 1 {
		t.Fatal(receipt)
	}
	for len(lead.PendingChildReports()) < session.MaxWaitingAgentMessages {
		if _, err := lead.PostChildMessage(mail[0]); err != nil {
			t.Fatal(err)
		}
	}
	if receipt := child.askParent(ctx, questions); !strings.Contains(receipt, session.ErrParentQueueFull.Error()) {
		t.Fatal(receipt)
	}
}
