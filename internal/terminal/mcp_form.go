package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gx/internal/agent"
	"gx/internal/mcp"
)

func formLabel(text string) string {
	quoted := strconv.QuoteToGraphic(text)
	return quoted[1 : len(quoted)-1]
}

type formSelection struct {
	index int
	text  string
}

func (t *Terminal) selectFormAnswer(ctx context.Context, text string, options []string, free bool) (formSelection, error) {
	opts := make([]agent.QuestionOption, len(options))
	for i, label := range options {
		opts[i].Label = formLabel(label)
		if opts[i].Label == "" {
			opts[i].Label = `""`
		}
	}
	b := &questionBatch{choicesOnly: !free, allowEmpty: free, entries: []agent.Question{{Text: text, Options: opts}}, selected: []int{0}, drafts: make([]composer, 1), answers: make([]string, 1)}
	if free {
		b.selected[0] = len(opts)
	}
	answer, err := t.awaitQuestion(question{ctx: ctx, batch: b, response: make(chan string, 1)})
	if err != nil || answer == "" {
		return formSelection{index: -1}, err
	}
	return formSelection{b.selected[0], b.answers[0]}, nil
}

func (t *Terminal) formValue(ctx context.Context, server, message string, field mcp.FormField, previous json.RawMessage) (json.RawMessage, string, error) {
	requirement := "optional"
	if field.Required {
		requirement = "required"
	}
	head := fmt.Sprintf("MCP server %s requests %s (%s, %s). %s", formLabel(server), formLabel(field.Name), field.Kind, requirement, formLabel(message))
	for _, s := range []string{field.Title, field.Description} {
		if s != "" {
			head += " " + formLabel(s)
		}
	}
	var chosen []bool
	if field.Kind == "array" {
		chosen = make([]bool, len(field.Options))
		var kept []string
		_ = json.Unmarshal(previous, &kept)
		for i, opt := range field.Options {
			chosen[i] = slices.Contains(kept, opt.Value)
		}
	}
	titles := make(map[string]int)
	for _, o := range field.Options {
		titles[o.Label]++
	}
	for _, control := range []string{"Done", "Decline", "Skip", "Cancel", "Keep " + string(previous)} {
		titles[control]++
	}
	var problem string
	for {
		var labels []string
		if field.Kind == "boolean" {
			labels = []string{"Yes", "No"}
		}
		for i, opt := range field.Options {
			label := opt.Label
			if titles[label] > 1 {
				label += " (" + opt.Value + ")"
			}
			if field.Kind == "array" {
				if chosen[i] {
					label = "[x] " + label
				} else {
					label = "[ ] " + label
				}
			}
			labels = append(labels, label)
		}
		done := -1
		if field.Kind == "array" {
			done = len(labels)
			labels = append(labels, "Done")
		}
		use := -1
		if previous != nil {
			use = len(labels)
			labels = append(labels, "Keep "+string(previous))
		}
		skip := -1
		if !field.Required {
			skip = len(labels)
			labels = append(labels, "Skip")
		}
		decline := len(labels)
		labels = append(labels, "Decline", "Cancel")
		free := field.Kind != "boolean" && field.Options == nil
		selection, err := t.selectFormAnswer(ctx, head+problem, labels, free)
		if err != nil || selection.index < 0 {
			return nil, "cancel", err
		}
		i := selection.index
		var value json.RawMessage
		switch {
		case i == decline+1:
			return nil, "cancel", nil
		case i == decline:
			return nil, "decline", nil
		case i == skip:
			return nil, "", nil
		case i == use:
			value = previous
		case i == done:
			list := []string{}
			for j, v := range chosen {
				if v {
					list = append(list, field.Options[j].Value)
				}
			}
			value, _ = json.Marshal(list)
		case field.Kind == "array":
			chosen[i] = !chosen[i]
			continue
		case field.Kind == "boolean":
			value = json.RawMessage(strconv.FormatBool(i == 0))
		case field.Options != nil:
			value, _ = json.Marshal(field.Options[i].Value)
		case field.Kind == "string":
			value, _ = json.Marshal(selection.text)
		default:
			value = json.RawMessage(strings.TrimSpace(selection.text))
		}
		if err := field.Check(value); err != nil {
			problem = "\n" + err.Error()
			continue
		}
		return value, "", nil
	}
}

func (t *Terminal) confirmMCP(ctx context.Context, server string, form mcp.Form) (mcp.FormAnswer, error) {
	values := make(map[string]json.RawMessage, len(form.Fields))
	for _, f := range form.Fields {
		if f.Default != nil {
			values[f.Name] = f.Default
		}
	}
	for {
		for _, f := range form.Fields {
			v, action, err := t.formValue(ctx, server, form.Message, f, values[f.Name])
			if err != nil || action != "" {
				return mcp.FormAnswer{Action: action}, err
			}
			if v == nil {
				delete(values, f.Name)
			} else {
				values[f.Name] = v
			}
		}
		// fx submits a compact single-select directly.
		if len(form.Fields) == 1 && form.Fields[0].Kind == "string" && len(form.Fields[0].Options) > 0 && len(form.Fields[0].Options) <= 3 {
			return mcp.FormAnswer{Action: "accept", Content: values}, nil
		}
		var reviewText strings.Builder
		fmt.Fprintf(&reviewText, "MCP server %s. %s\nCurrent values:", formLabel(server), formLabel(form.Message))
		for _, field := range form.Fields {
			value := "(skipped)"
			if raw := values[field.Name]; raw != nil {
				value = string(raw)
			}
			fmt.Fprintf(&reviewText, "\n%s = %s", formLabel(field.Name), formLabel(value))
		}
		options := []string{"Submit", "Edit", "Decline", "Cancel"}
		if len(form.Fields) == 0 {
			options = []string{"Submit", "Decline", "Cancel"}
		}
		review, err := t.selectFormAnswer(ctx, reviewText.String(), options, false)
		if err != nil || review.index < 0 {
			return mcp.FormAnswer{Action: "cancel"}, err
		}
		switch options[review.index] {
		case "Submit":
			return mcp.FormAnswer{Action: "accept", Content: values}, nil
		case "Cancel":
			return mcp.FormAnswer{Action: "cancel"}, nil
		case "Decline":
			return mcp.FormAnswer{Action: "decline"}, nil
		}
	}
}
