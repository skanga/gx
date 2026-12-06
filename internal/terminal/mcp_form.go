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

type formPresenter struct {
	urlNotice    func(string)
	selectAnswer func(context.Context, string, []string, bool) (formSelection, error)
	lineMode     bool
}

func (p formPresenter) formValue(ctx context.Context, server, message string, field mcp.FormField, previous json.RawMessage) (json.RawMessage, string, error) {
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
	if p.lineMode && (!field.Required || previous != nil) {
		action, err := p.fillAction(ctx, server, message, field)
		if err != nil || action == "cancel" {
			return nil, "cancel", err
		}
		switch action {
		case "Use default":
			return previous, "", nil
		case "Skip":
			return nil, "", nil
		}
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
		var selection formSelection
		var err error
		if p.lineMode && field.Kind == "array" {
			selection.index = done
			for i, opt := range field.Options {
				q := fmt.Sprintf("MCP server %s: include %s in %s?\nReason: %s", formLabel(server), formLabel(opt.Label), formLabel(field.Name), formLabel(message))
				answer, e := p.selectAnswer(ctx, q, []string{"Include", "Exclude"}, false)
				if e != nil || answer.index < 0 {
					return nil, "cancel", e
				}
				chosen[i] = answer.index == 0
			}
		} else {
			selection, err = p.selectAnswer(ctx, head+problem, labels, free)
		}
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
			if p.lineMode {
				retry, e := p.selectAnswer(ctx, "The answer did not satisfy the requested form constraints. "+err.Error(), []string{"Edit", "Cancel"}, false)
				if e != nil || retry.index != 0 {
					return nil, "cancel", e
				}
			}
			problem = "\n" + err.Error()
			continue
		}
		return value, "", nil
	}
}

func (p formPresenter) confirmMCP(ctx context.Context, server string, form mcp.Form) (mcp.FormAnswer, error) {
	if form.ConfirmBrowserCompletion {
		choice, err := p.selectAnswer(ctx, fmt.Sprintf("Complete the browser flow requested by MCP server %s before retrying.", formLabel(server)), []string{"I completed it / Retry", "Cancel"}, false)
		if err != nil || choice.index != 0 {
			return mcp.FormAnswer{Action: "cancel"}, err
		}
		return mcp.FormAnswer{Action: "accept"}, nil
	}
	if form.Browser != nil {
		return p.confirmURL(ctx, server, form.Browser)
	}
	values := make(map[string]json.RawMessage, len(form.Fields))
	for _, f := range form.Fields {
		if f.Default != nil {
			values[f.Name] = f.Default
		}
	}
	editing := false
	for {
		for _, f := range form.Fields {
			if editing && p.lineMode {
				q := fmt.Sprintf("MCP server %s: current value for %s is %s. Keep it or edit it?", formLabel(server), formLabel(f.Name), reviewValue(f, values[f.Name]))
				selection, err := p.selectAnswer(ctx, q, []string{"Keep current", "Edit value", "Cancel"}, false)
				if err != nil || selection.index < 0 || selection.index == 2 {
					return mcp.FormAnswer{Action: "cancel"}, err
				}
				if selection.index == 0 {
					continue
				}
				values[f.Name] = f.Default
			}
			v, action, err := p.formValue(ctx, server, form.Message, f, values[f.Name])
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
		if !p.lineMode && len(form.Fields) == 1 && form.Fields[0].Kind == "string" && len(form.Fields[0].Options) > 0 && len(form.Fields[0].Options) <= 3 {
			return mcp.FormAnswer{Action: "accept", Content: values}, nil
		}
		var reviewText strings.Builder
		fmt.Fprintf(&reviewText, "Review the completed form requested by MCP server %s.\nReason: %s\nCurrent values:", formLabel(server), formLabel(form.Message))
		for _, f := range form.Fields {
			fmt.Fprintf(&reviewText, "\n- %s: %s", formLabel(f.Name), reviewValue(f, values[f.Name]))
		}
		options := []string{"Submit", "Edit", "Decline", "Cancel"}
		if len(form.Fields) == 0 {
			options = []string{"Submit", "Decline", "Cancel"}
		}
		review, err := p.selectAnswer(ctx, reviewText.String(), options, false)
		if err != nil || review.index < 0 {
			return mcp.FormAnswer{Action: "cancel"}, err
		}
		switch options[review.index] {
		case "Edit":
			editing = true
		case "Submit":
			return mcp.FormAnswer{Action: "accept", Content: values}, nil
		case "Cancel":
			return mcp.FormAnswer{Action: "cancel"}, nil
		case "Decline":
			return mcp.FormAnswer{Action: "decline"}, nil
		}
	}
}

func reviewValue(f mcp.FormField, raw json.RawMessage) string {
	if raw == nil {
		return "(skipped)"
	}
	if f.Kind == "string" && len(f.Options) > 0 {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			for _, o := range f.Options {
				if o.Value == value {
					for _, other := range f.Options {
						if other.Value != value && other.Label == o.Label {
							return formLabel(o.Label + " (" + value + ")")
						}
					}
					return formLabel(o.Label)
				}
			}
		}
	}
	// JSON escapes ASCII controls. Replace nonprinting Unicode before display.
	return strings.Map(func(r rune) rune {
		if !strconv.IsGraphic(r) {
			return '�'
		}
		return r
	}, string(raw))
}

func (p formPresenter) fillAction(ctx context.Context, server, message string, field mcp.FormField) (string, error) {
	labels := []string{"Enter a value"}
	if field.Options != nil {
		labels[0] = "Choose from list"
	}
	if field.Default != nil {
		if field.Kind == "array" {
			labels = append([]string{"Use default"}, labels...)
		} else {
			labels = append(labels, "Use default")
		}
	}
	if !field.Required {
		labels = append(labels, "Skip")
	}
	q := fmt.Sprintf("MCP server %s: choose how to fill %s.\nReason: %s", formLabel(server), formLabel(field.Name), formLabel(message))
	selected, err := p.selectAnswer(ctx, q, labels, false)
	if err != nil || selected.index < 0 {
		return "cancel", err
	}
	return labels[selected.index], nil
}
