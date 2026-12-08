package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
	"gx/internal/model"
	"gx/internal/session"
)

type questionSessionKey struct{}

// QuestionSession returns the conversation that issued the current question.
func QuestionSession(ctx context.Context) string {
	id, _ := ctx.Value(questionSessionKey{}).(string)
	return id
}

type Question struct {
	Text    string
	Options []QuestionOption
}

type QuestionOption struct{ Label, Description string }

func questionEscape(r rune) bool {
	return unicode.IsControl(r) || (r >= 0x200b && r <= 0x200f) ||
		(r >= 0x2028 && r <= 0x202e) || (r >= 0x2060 && r <= 0x206f) || r == 0xfeff
}

// Questions and descriptions preserve Markdown indentation. Option labels fit on one line.
func questionText(s string, inline bool) string {
	if strings.IndexFunc(s, questionEscape) < 0 {
		return s
	}
	if inline {
		s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || (r >= '\t' && r <= '\r') }), " ")
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	var out strings.Builder
	column, segment := 0, 0
	for _, r := range s {
		switch {
		case r == '\n':
			out.WriteByte('\n')
			column, segment = 0, out.Len()
		case r == '\t':
			column += uniseg.StringWidth(out.String()[segment:])
			spaces := 4 - column%4
			out.WriteString(strings.Repeat(" ", spaces))
			column, segment = column+spaces, out.Len()
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&out, "\\x%02x", r)
		case questionEscape(r):
			fmt.Fprintf(&out, "\\u{%04x}", r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func questionArray(v any) ([]any, bool) {
	if s, ok := v.(string); ok {
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, false
		}
	}
	a, ok := v.([]any)
	return a, ok
}

func parseQuestions(args map[string]any) ([]Question, error) {
	if args == nil {
		return nil, fmt.Errorf("invalid arguments; provide {questions}")
	}
	v, ok := args["questions"]
	if !ok {
		return nil, fmt.Errorf("missing required array \"questions\"")
	}
	items, ok := questionArray(v)
	if !ok {
		return nil, fmt.Errorf("\"questions\" must be an array")
	}
	if len(items) < 1 || len(items) > 20 {
		return nil, fmt.Errorf("provide 1 to 20 questions")
	}
	questions := make([]Question, len(items))
	for i, item := range items {
		q, err := parseQuestion(item)
		if err != nil {
			return nil, fmt.Errorf("question %d%s", i+1, err)
		}
		questions[i] = q
	}
	return questions, nil
}

func parseQuestion(item any) (Question, error) {
	var q Question
	obj, ok := item.(map[string]any)
	if !ok {
		return q, fmt.Errorf(": must be an object with a \"question\" and \"options\"")
	}
	text, err := questionString(obj, "question")
	if err != nil {
		return q, fmt.Errorf(": %w", err)
	}
	q.Text = questionText(text, false)
	v, ok := obj["options"]
	if !ok {
		return q, fmt.Errorf(": requires an \"options\" array")
	}
	items, ok := questionArray(v)
	if !ok {
		return q, fmt.Errorf(": \"options\" must be an array")
	}
	if len(items) < 2 || len(items) > 6 {
		return q, fmt.Errorf(": provide 2 to 6 options")
	}
	var labels []string
	for i, item := range items {
		option, ok := item.(map[string]any)
		if !ok {
			return q, fmt.Errorf(", option %d: must be an object with a \"label\"", i+1)
		}
		label, err := questionString(option, "label")
		if err != nil {
			return q, fmt.Errorf(", option %d: %w", i+1, err)
		}
		label = questionText(label, true)
		for _, prior := range labels {
			if strings.EqualFold(prior, label) {
				return q, fmt.Errorf(", option %d: label repeats an earlier option; labels must be unique within a question", i+1)
			}
		}
		labels = append(labels, label)
		if strings.EqualFold(label, "Other") {
			continue
		}
		desc, _ := option["description"].(string)
		var lines []string
		for _, line := range strings.Split(questionText(strings.Trim(desc, " \n\r\t"), false), "\n") {
			if line = strings.TrimRight(line, " \t"); line != "" {
				lines = append(lines, line)
			}
		}
		q.Options = append(q.Options, QuestionOption{label, strings.Join(lines, "\n")})
	}
	return q, nil
}

func questionString(obj map[string]any, key string) (string, error) {
	v, ok := obj[key]
	if !ok {
		return "", fmt.Errorf("requires a %q string", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%q must be a string", key)
	}
	if s = strings.Trim(s, " \t\r\n"); s == "" {
		if key == "question" {
			key = "question text"
		}
		return "", fmt.Errorf("%s must not be empty", key)
	}
	return s, nil
}

func (a *Agent) askQuestions(ctx context.Context, call model.Call, lifecycle *toolHooks) error {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		args = nil
	}
	if _, legacy := args["permission_request_id"]; legacy {
		return a.recordSkipped(call, "invalid", "(ask_user_question: permission_request_id is no longer supported; use the safety review advice to choose a different action)")
	}
	if err := a.Session.Start(call, "Ask for a decision"); err != nil {
		return err
	}
	result := "(ask_user_question is only available in the interactive shell; ask the user freeform instead)"
	status := "completed"
	if a.parentAgent != nil || a.AskQuestions != nil {
		questions, err := parseQuestions(args)
		if err != nil {
			result = "(ask_user_question: " + err.Error() + ")"
		} else if a.parentAgent != nil {
			result = a.askParent(ctx, questions)
		} else {
			resumeClock := a.pauseRosterTurn("has a question")
			answers, err := a.AskQuestions(context.WithValue(ctx, questionSessionKey{}, a.Session.ID()), questions)
			resumeClock()
			switch {
			case ctx.Err() != nil:
				result = ctx.Err().Error()
				status = "cancelled"
			case err != nil:
				result = err.Error()
				status = "error"
			case answers == nil:
				result = model.QuestionCancelled
			case len(answers) != len(questions):
				result = "question answer count mismatch"
				status = "error"
			default:
				batch := make([]model.QuestionAnswer, len(questions))
				for i, q := range questions {
					batch[i] = model.QuestionAnswer{Question: q.Text, Answer: answers[i]}
				}
				data, _ := json.Marshal(batch)
				result = string(data)
			}
		}
	}
	result, err := lifecycle.finish(ctx, call, status, session.ToolResultRecord{Text: result})
	if err != nil {
		return err
	}
	if a.ToolEvent != nil {
		a.ToolEvent(call, "", status, result, nil)
	}
	if a.ShowQuestionResult == nil || !a.ShowQuestionResult(status, result) {
		a.Print(result + "\n")
	}
	return nil
}

func (a *Agent) askParent(ctx context.Context, questions []Question) string {
	var msg strings.Builder
	if len(questions) == 1 {
		msg.WriteString("I have a question for you.\n")
	} else {
		msg.WriteString("I have questions for you.\n")
	}
	for i, q := range questions {
		fmt.Fprintf(&msg, "\n%d. %s\n", i+1, q.Text)
		for _, option := range q.Options {
			fmt.Fprintf(&msg, "   - %s", option.Label)
			if option.Description != "" {
				msg.WriteString(": " + option.Description)
			}
			msg.WriteByte('\n')
		}
	}
	msg.WriteString("\nAnswer with the subagent tool using action \"message\" to me. If only the user can answer, ask them with ask_user_question, explain who asks and why, and send me their answer.")
	var why string
	switch {
	case msg.Len() > maxChildMessageBytes:
		why = "the question is too long to send. Ask a shorter one."
	case a.rootAgent().UpdateRestart != nil && a.rootAgent().UpdateRestart.Pending():
		why = "your parent is waiting to restart."
	default:
		if err := a.postMessageToParent(ctx, msg.String()); err != nil {
			why = err.Error()
		}
	}
	if why != "" {
		return "gx could not send your question to your parent: " + why + " Decide from your task, or end your turn with the question as your report."
	}
	return "gx sent your question to your parent. Its answer arrives as a message from your parent. End this turn with a short status unless other work can proceed without the answer."
}
