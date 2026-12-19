package terminal

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	"gx/internal/agent"
	"gx/internal/gateway"
	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/syntax"
)

type recoveryAction uint8

const (
	retryRequest recoveryAction = iota
	changeRequestModel
	useGeminiKey
	signInForRequest
	openWaitingChild
	stopWaitingChild
	cancelRequest
)

type questionBatch struct {
	retryOnSwitch               bool
	cancelTurnOnDismiss         bool
	recoveryActions             []recoveryAction
	choicesOnly                 bool
	allowEmpty                  bool
	entries                     []agent.Question
	current                     int
	selected                    []int
	drafts                      []composer
	answers                     []string
	renderedPage, renderedWidth int
	heading                     []string
	options                     [][]questionOptionRow
}

func choiceBatch(entry agent.Question, selected int) *questionBatch {
	return &questionBatch{entries: []agent.Question{entry}, choicesOnly: true, selected: []int{selected}, drafts: make([]composer, 1), answers: make([]string, 1)}
}

func (t *Terminal) askRequestRecovery(ctx context.Context, child string, retry session.RequestRetry) error {
	cause := retry.Cause
	if cause == "sign_in" {
		// Closing this question also releases the UI when a different process
		// signs in, or the three-minute retry becomes due.
		wait, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		renewed := errors.New("retry saved login")
		loginChanged := gateway.StoredLoginChanged
		if retry.SignInProvider == "codex" || retry.SignInProvider == "grok" {
			client := t.NewProvider(retry.SignInProvider)
			loginChanged = func(_ context.Context, previous string) bool {
				return client.StoredSubscriptionLoginChanged(previous, retry.SubscriptionAccount)
			}
		}
		go func() {
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for {
				if time.Now().UnixMilli() >= retry.SignInRetryAt || loginChanged(wait, retry.SignInFingerprint) {
					cancel(renewed)
					return
				}
				select {
				case <-wait.Done():
					return
				case <-tick.C:
				}
			}
		}()
		err := t.requestRecoveryChoice(wait, child, retry)
		if context.Cause(wait) == renewed && ctx.Err() == nil {
			return nil
		}
		return err
	}
	return t.requestRecoveryChoice(ctx, child, retry)
}

func (t *Terminal) requestRecoveryChoice(ctx context.Context, child string, retry session.RequestRetry) error {
	cause := retry.Cause
	if child == "" && cause == "content_filter" {
		_, err := t.awaitQuestion(question{ctx: ctx, text: "Blocked by the content filter · press Esc and rephrase", status: "Blocked by the content filter", prefix: "Enter to retry> ", response: make(chan string, 1)})
		return err
	}
	entry := agent.Question{Text: "Out of credits. What should gx do?", Options: []agent.QuestionOption{
		{Label: "I added credits, retry", Description: "Send the request again."},
		{Label: "Switch to another model", Description: "Retry this request on the selected model."},
		{Label: "Cancel this turn", Description: "Stop this request."},
	}}
	if child != "" {
		entry.Text = child + ": " + entry.Text
		entry.Options[1].Description = "Retry this subagent’s request on the selected model."
	}
	actions := []recoveryAction{retryRequest, changeRequestModel, cancelRequest}
	if cause == "too_long" || cause == "invalid_request" || cause == "content_filter" || cause == "sign_in" {
		reason, hint := model.ErrRequestRejected.Error(), "press Esc"
		if cause == "sign_in" {
			name := "Vercel"
			if retry.SignInProvider == "codex" {
				name = "Codex"
			} else if retry.SignInProvider == "grok" {
				name = "Grok"
			}
			reason, hint = "Sign-in expired", "waiting for "+name+" sign-in · retries automatically in 3 minutes"
		} else if cause == "too_long" {
			reason, hint = "Still too long after compacting", "press Esc and shorten your message"
		} else if cause == "content_filter" {
			reason, hint = "Blocked by the content filter", "press Esc and rephrase"
		}
		entry = agent.Question{Text: reason + " · " + hint, Options: []agent.QuestionOption{{Label: "Retry", Description: "Press Enter to send the request again."}}}
		actions = []recoveryAction{retryRequest}
		if cause == "sign_in" && child == "" {
			entry.Options = append(entry.Options, agent.QuestionOption{Label: "Sign in"}, agent.QuestionOption{Label: "Cancel this turn"})
			actions = append(actions, signInForRequest, cancelRequest)
		}
		if child != "" {
			entry.Text = child + ": " + reason
			entry.Options[0].Description = ""
			if cause == "invalid_request" || cause == "sign_in" {
				entry.Options = append(entry.Options, agent.QuestionOption{Label: "Sign in"})
				actions = append(actions, signInForRequest)
			}
			if cause != "content_filter" {
				entry.Options = append(entry.Options, agent.QuestionOption{Label: "Change model"})
				actions = append(actions, changeRequestModel)
			}
			entry.Options = append(entry.Options,
				agent.QuestionOption{Label: "Open " + child + "'s screen"},
				agent.QuestionOption{Label: "Stop " + child})
			actions = append(actions, openWaitingChild, stopWaitingChild)
		}
	}
	if cause == "daily_limit" {
		entry.Text = "Daily limit reached for " + clean(retry.DailyLimitModel) + ". What should gx do?"
		entry.Options = []agent.QuestionOption{{Label: "Switch to another model", Description: "Open the model picker with your message back in the composer."}}
		actions = []recoveryAction{changeRequestModel}
		if child != "" {
			entry.Text = child + ": Daily limit reached"
			entry.Options = []agent.QuestionOption{{Label: "Change model"}, {Label: "Open " + child + "'s screen"}, {Label: "Stop " + child}}
			actions = append(actions, openWaitingChild, stopWaitingChild)
		} else {
			help := "Switch models: /model"
			if retry.OfferGeminiKey {
				help += "    Use a Gemini API key: /provider google api-key"
				entry.Options = append(entry.Options, agent.QuestionOption{Label: "Use a Gemini API key", Description: "Enter an API key with your message kept in the composer."})
				actions = append(actions, useGeminiKey)
			}
			t.print(help + "\n")
			entry.Options = append(entry.Options, agent.QuestionOption{Label: "Cancel this turn", Description: "Stop this request."})
			actions = append(actions, cancelRequest)
		}
	}
	for {
		b := choiceBatch(entry, 0)
		b.recoveryActions = actions
		b.retryOnSwitch = child == "" && cause == "quota_exhausted"
		answer, err := t.awaitQuestion(question{ctx: ctx, childID: agent.QuestionSession(ctx), showOnParent: child != "", batch: b, response: make(chan string, 1)})
		if err != nil {
			return err
		}
		if answer == "" {
			return context.Canceled
		}
		if answer == "switched" {
			return agent.ErrRetryOnSelectedModel
		}
		if query, ok := strings.CutPrefix(answer, "/model"); ok {
			return &agent.RecoveryPickerRequest{Query: strings.TrimSpace(query)}
		}
		switch actions[b.selected[0]] {
		case retryRequest:
			return nil
		case useGeminiKey:
			return &agent.RecoveryPickerRequest{UseGeminiKey: true}
		case changeRequestModel:
			return &agent.RecoveryPickerRequest{}
		case signInForRequest:
			if retry.SignInProvider == "codex" || retry.SignInProvider == "grok" {
				present := func(link string) { t.print("Open " + clean(link) + " to sign in.\n") }
				var err error
				if retry.SignInProvider == "grok" {
					err = gateway.GrokLogin(ctx, present, func(ctx context.Context) (string, error) {
						return t.awaitQuestion(question{ctx: ctx, childID: agent.QuestionSession(ctx), showOnParent: child != "", text: "Paste the code shown by xAI, or complete sign-in in your browser.", prefix: "Code> ", response: make(chan string, 1)})
					})
				} else {
					err = t.NewProvider("codex").Login(ctx, present)
				}
				if err == nil {
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				t.print("Sign-in ended: " + clean(err.Error()) + "\n")
				continue
			}
			if cause != "sign_in" && gateway.LocalRequestAuth().Source != "Vercel login" {
				continue
			}
			err := t.vercelDeviceLogin(ctx)
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.print("Sign-in ended: " + clean(err.Error()) + "\n")
		default:
			return context.Canceled
		}
	}
}

func (t *Terminal) vercelDeviceLogin(ctx context.Context) error {
	return gateway.DeviceLogin(ctx, func(page, code string) {
		t.print(fmt.Sprintf("Open %s and verify code %s.\n", gateway.SafeLine(page), gateway.SafeLine(code)))
	}, func(ctx context.Context, teams []gateway.LoginTeam, selected int) (int, error) {
		q := agent.Question{Text: "Choose a Vercel team"}
		for _, team := range teams {
			q.Options = append(q.Options, agent.QuestionOption{Label: gateway.SafeLine(team.Slug)})
		}
		picker := choiceBatch(q, selected)
		reply, err := t.awaitQuestion(question{ctx: ctx, childID: agent.QuestionSession(ctx), showOnParent: true, batch: picker, response: make(chan string, 1)})
		if err != nil {
			return 0, err
		}
		if reply == "" {
			return 0, context.Canceled
		}
		return picker.selected[0], nil
	})
}

// The input loop knows whether the root scheduler currently owns its children.
// Use it only to snapshot and commit the choice. Catalog I/O and hooks run
// outside those visits so the parent keeps accepting work.
type childModelResult struct {
	notice string
	err    error
}

func (t *Terminal) selectListedChildModel(ctx context.Context, row session.LiveAgent, command, query string, modelAccess chan<- func(bool)) childModelResult {
	access := func(visit func(*agent.Agent) error) error {
		reply := make(chan error, 1)
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case modelAccess <- func(foreground bool) { reply <- t.Agent.WithChildSettings(row, foreground, command != "/model", visit) }:
			}
			err := <-reply
			if !errors.Is(err, agent.ErrParentBusy) {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	if command == "/model" {
		return childModelResult{err: t.Agent.SelectListedChildModel(ctx, row, query, access)}
	}
	notice, err := t.childTurnOptions(ctx, row, command, query, access)
	return childModelResult{notice, err}
}

func (t *Terminal) pickChildModel(ctx context.Context, child *agent.Agent, client *provider.Client, name, query string, current model.TurnSelection, models []provider.CatalogModel) (model.TurnSelection, error) {
	preset, _ := ctx.Value(childPresetKey{}).(map[string]any)
	p := liveModelChoices(models, current.Model, client)
	if preset == nil && len(p.items) == 0 && query == "" && p.retryCatalogAt.IsZero() {
		return model.TurnSelection{}, fmt.Errorf("provider returned no models for %s", name)
	}
	label := "Choose a model for " + name + "."
	var picked model.TurnSelection
	advance := func(stage *sessionPicker) *sessionPicker {
		var next *sessionPicker
		next, picked = t.nextModelStage(stage, current)
		if next != nil && next.label == "Reasoning" {
			next.childSpeed = current.Speed()
		}
		return next
	}
	submit := func(reply chan string) {
		t.checkChildModel(ctx, child, current, picked, reply)
	}
	if preset != nil {
		var err error
		picked, err = shortcutSelection(client, models, preset)
		if err != nil {
			return model.TurnSelection{}, err
		}
		p = nil
	} else if query != "" {
		id, effort, fast, ultra, err := typedModelChoice(client, models, modelCommandArgs(models, query))
		if err != nil {
			return model.TurnSelection{}, err
		}
		picked = current
		picked.Model, picked.Effort = id, effort
		if fast != nil {
			picked.Fast, picked.Ultrafast = *fast, ultra
		}
		p = nil
	}
	answer, err := t.awaitQuestion(question{ctx: ctx, childID: agent.QuestionSession(ctx), showOnParent: true, modelPicker: p, advanceModel: advance, submitModel: submit, text: label, status: blockedStatus("question", label), response: make(chan string, 1)})
	if err != nil || answer == "" {
		return model.TurnSelection{}, err
	}
	return picked, nil
}

func (t *Terminal) askQuestions(ctx context.Context, entries []agent.Question) ([]string, error) {
	b := &questionBatch{cancelTurnOnDismiss: true, entries: entries, selected: make([]int, len(entries)), drafts: make([]composer, len(entries)), answers: make([]string, len(entries))}
	answer, err := t.awaitQuestion(question{ctx: ctx, childID: agent.QuestionSession(ctx), batch: b, response: make(chan string, 1)})
	if err != nil || answer == "" {
		return nil, err
	}
	return b.answers, nil
}

func (b *questionBatch) status() string {
	q := b.entries[b.current]
	var choices strings.Builder
	for i, opt := range q.Options {
		if choices.Len() > 1500 {
			choices.WriteString(" …")
			break
		}
		fmt.Fprintf(&choices, " [%d] %s", i+1, statusLine(opt.Label, 160))
	}
	if !b.choicesOnly {
		fmt.Fprintf(&choices, " [%d] Other (free text)", len(q.Options)+1)
	}
	head := fmt.Sprintf("Q%d of %d: ", b.current+1, len(b.entries))
	message := head + statusLine(q.Text, 2048-len(head)-choices.Len()) + choices.String()
	return blockedStatus("question", message)
}

// A numbered key confirms a listed choice. Other keeps its draft until Enter.
func (b *questionBatch) input(ev inputEvent) (finished, cancelled bool) {
	i := b.current
	opts := b.entries[i].Options
	count := len(opts)
	if !b.choicesOnly {
		count++
	}
	draft := &b.drafts[i]
	at := b.selected[i]
	switch {
	case ev.pasted:
		if at == len(opts) {
			draft.insertPaste(clean(ev.line), false)
		}
		return false, false
	case ev.submit:
		if ev.line != "" {
			if n, err := strconv.Atoi(ev.line); err == nil && n >= 1 && n <= count && at != len(opts) {
				at = n - 1
				b.selected[i] = at
				if at == len(opts) {
					return false, false
				}
			} else if b.choicesOnly {
				return false, false
			} else {
				at = len(opts)
				b.selected[i] = at
				draft.set(ev.line)
			}
		}
	case ev.key == 27 || ev.key == 3:
		return true, true
	case ev.key == '\t':
		draft.movingVertically = false
		b.current = (i + 1) % len(b.entries)
		b.drafts[b.current].movingVertically = false
		return false, false
	case ev.key == up || ev.key == down || ev.key == selectUp || ev.key == selectDown:
		delta := 1
		if ev.key == up || ev.key == selectUp {
			delta = -1
		}
		if at == len(opts) && (ev.key == up || ev.key == down) && draft.moveVisualRow(delta) {
			return false, false
		}
		draft.movingVertically = false
		b.selected[i] = (at + delta + count) % count
		return false, false
	case ev.key == '\n':
		return false, false
	case ev.key == '\r':
	case at == len(opts):
		draft.editDecision(ev.key)
		return false, false
	case ev.key == left || ev.key == wordLeft:
		if i > 0 {
			b.current--
			b.drafts[b.current].movingVertically = false
		}
		return false, false
	case ev.key >= '1' && ev.key <= '9' && ev.key < '1'+key(count):
		at = int(ev.key - '1')
		b.selected[i] = at
		if at == len(opts) {
			return false, false
		}
	default:
		return false, false
	}
	if at == len(opts) {
		answer := draft.expandedDraft()
		if !b.allowEmpty && strings.TrimSpace(answer) == "" {
			return false, false
		}
		b.answers[i] = answer
	} else {
		b.answers[i] = opts[at].Label
	}
	for step := 1; step <= len(b.entries); step++ {
		next := (i + step) % len(b.entries)
		if !b.allowEmpty && b.answers[next] == "" {
			b.current = next
			return false, false
		}
	}
	return true, false
}

// Each option row has separate label and description spans so moving the
// selection changes only the label, even when both share a terminal line.
type questionOptionRow struct {
	label, description string
	gap                int
}

func questionDescriptionColumn(width int) int {
	switch {
	case width >= 72:
		return 37
	case width >= 52:
		return 29
	default:
		return 0
	}
}

func questionOptionRows(number int, label, description string, width int, sideBySide, color bool, palette syntax.Palette) []questionOptionRow {
	prefix := fmt.Sprintf("  [%d] ", number)
	indent := min(len(prefix), max(0, width-2))
	column := 0
	if sideBySide && description != "" {
		column = questionDescriptionColumn(width)
	}
	labelWidth := width
	if column > 0 {
		labelWidth = column - 1
	}
	writer := blockWriter{width: labelWidth, indent: indent, continuation: strings.Repeat(" ", indent)}
	writer.writeCells(prefix)
	writer.writeWords(label)
	var rows []questionOptionRow
	for _, line := range strings.Split(writer.out.String(), "\n") {
		rows = append(rows, questionOptionRow{label: line})
	}
	if description == "" {
		return rows
	}
	start := 0
	if column == 0 {
		start = len(rows)
		column = indent
	}
	descWidth := max(1, width-column)
	rendered := questionMarkdown(description, descWidth, color, palette)
	open, close := palette.Style("dim", "", "")
	restoreDim := strings.NewReplacer("\x1b[0m", "\x1b[0m"+open, "\x1b[39m", "\x1b[39m"+open)
	for _, line := range strings.Split(rendered, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		wordWrap := blockWriter{width: descWidth}
		wordWrap.writeWords(line)
		for _, part := range strings.Split(wordWrap.out.String(), "\n") {
			if start == len(rows) {
				rows = append(rows, questionOptionRow{})
			}
			r := &rows[start]
			r.gap = max(0, column-blockWidth(r.label))
			r.description = open + restoreDim.Replace(part) + close
			start++
		}
	}
	return rows
}

// Keep the question on screen while scrolling the choices. Count hidden
// choices by their label rows so a wrapped description counts only once.
func questionWindow(heading, body []string, starts []int, focus, end, width, height int, palette syntax.Palette) ([]string, int) {
	if len(heading)+len(body) <= height {
		return append(append([]string(nil), heading...), body...), len(heading) + focus
	}
	if height <= 1 {
		return body[focus : focus+1], 0
	}
	headCount := min(len(heading), max(1, height-min(3, len(body))-1))
	rows := append([]string(nil), heading[:headCount]...)
	if headCount < len(heading) {
		last := rows[headCount-1 : headCount]
		clipPanelLines(last, max(0, width-1))
		last[0] = strings.TrimRight(last[0], " ") + "…"
	}
	spare := height - len(rows)
	if spare > min(3, len(body)) {
		rows = append(rows, "")
		spare--
	}
	top, count := 0, min(spare, len(body))
	if len(body) > spare {
		if spare < 3 {
			top = max(0, focus-spare+1)
		} else if end <= spare-1 {
			count = spare - 1
		} else {
			top = min(focus, max(0, end-(spare-2)))
			if next := sort.SearchInts(starts, top); next < len(starts) && starts[next] <= focus {
				top = starts[next]
			}
			if top+spare-1 >= len(body) {
				top, count = len(body)-(spare-1), spare-1
			} else if top == 0 {
				count = spare - 1
			} else {
				count = spare - 2
			}
		}
	}
	marker := func(arrow string, hidden int) string {
		label := arrow + " more"
		if hidden > 0 {
			label = fmt.Sprintf("%s %d more", arrow, hidden)
		}
		line := []string{label}
		clipPanelLines(line, width)
		return palette.Paint("dim", line[0])
	}
	if top > 0 && spare >= 3 {
		rows = append(rows, marker("↑", sort.SearchInts(starts, top)))
	}
	cursor := len(rows) + focus - top
	rows = append(rows, body[top:top+count]...)
	if top+count < len(body) && spare >= 3 {
		rows = append(rows, marker("↓", len(starts)-sort.SearchInts(starts, top+count)))
	}
	return rows, cursor
}

func (t *Terminal) drawQuestion(b *questionBatch) {
	i := b.current
	q := b.entries[i]
	width, height := 80, 24
	if t.raw {
		if w, h, err := t.size(); err == nil && w >= 2 && h >= 2 {
			width, height = w, h
		}
	}
	head := fmt.Sprintf("Q%d of %d: ", i+1, len(b.entries))
	budget := width - 1
	var palette syntax.Palette
	if t.raw && t.themePalette != nil {
		palette = *t.themePalette
	}
	if b.renderedWidth != width || b.renderedPage != i {
		heading := q.Text
		if !b.choicesOnly && !b.allowEmpty {
			heading = questionMarkdown(q.Text, budget-len(head), false, syntax.Palette{})
		}
		b.heading = nil
		for _, line := range strings.Split(head+heading, "\n") {
			b.heading = append(b.heading, wrapRows(line, budget)...)
		}
		b.options = nil
		for n, opt := range q.Options {
			b.options = append(b.options, questionOptionRows(n+1, opt.Label, opt.Description, budget, t.raw, t.colorEnabled(), palette))
		}
		if !b.choicesOnly {
			b.options = append(b.options, questionOptionRows(len(q.Options)+1, "Other (free text)", "", budget, t.raw, t.colorEnabled(), palette))
		}
		b.renderedWidth, b.renderedPage = width, i
	}
	var rows []string
	var starts []int
	selectedRow := 0
	for n, option := range b.options {
		starts = append(starts, len(rows))
		selected := n == b.selected[i]
		slot := "dim"
		if selected {
			slot = "selected_completion"
			selectedRow = len(rows)
		}
		for j, r := range option {
			label := r.label
			if selected && j == 0 {
				// The marker occupies the first of the two indent cells.
				label = "❯" + strings.TrimPrefix(label, " ")
			}
			rows = append(rows, palette.Paint(slot, label)+strings.Repeat(" ", r.gap)+r.description)
		}
	}
	if !t.raw {
		t.print(strings.Join(b.heading, "\n") + "\n" + strings.Join(rows, "\n") + "\nChoose a number or enter an answer: ")
		return
	}
	freeform := b.selected[i] == len(q.Options)
	cursorColumn := 0
	if freeform {
		answer, offset, column := questionAnswerRows(&b.drafts[i], budget, height, palette)
		selectedRow = len(rows) + offset
		rows = append(rows, answer...)
		cursorColumn = column
	}
	end := len(rows)
	if freeform {
		end = selectedRow + 1
	} else if next := b.selected[i] + 1; next < len(starts) {
		end = starts[next]
	}
	rows, selectedRow = questionWindow(b.heading, rows, starts, selectedRow, end, budget, height-1, palette)
	hint := questionHint(budget, i, len(b.entries), len(b.options), freeform)
	cursorRow := 0
	if freeform {
		cursorRow = selectedRow
	}
	t.drawPanelAt(append(rows, palette.Paint("dim", hint)), cursorRow, cursorColumn, width, height)
}

// Keep the same cell boundaries for painting and vertical cursor movement.
// Only render rows near the cursor, even when the user pasted a large answer.
func questionAnswerRows(d *composer, width, height int, palette syntax.Palette) ([]string, int, int) {
	prefix := "Answer: "
	if width <= len(prefix) {
		prefix = ""
	}
	content := width - len(prefix)
	if d.rows == nil || d.layoutCols != width {
		if d.layoutCols != width {
			d.movingVertically = false
		}
		d.layoutCols = width
		d.rows = d.wrapDraft(width, content, content, false)
	}
	at := draftRowAt(d.rows, d.cursor)
	start, end := max(0, at-height), min(len(d.rows), at+height+1)
	lines := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		indent := strings.Repeat(" ", len(prefix))
		if i == 0 {
			indent = prefix
		}
		lines = append(lines, palette.Paint("selected_completion", indent+d.displayRow(d.rows[i], palette)))
	}
	col := len(prefix) + blockWidth(d.rowSegment(d.rows[at], d.cursor, palette))
	return lines, at - start, min(width, col)
}

func questionHint(width, index, total, choices int, free bool) string {
	tabs, shortTabs := "", ""
	if total > 1 {
		tabs = "tab questions    "
		shortTabs = "tab questions · "
	}
	const finish = "enter answer · esc cancel"
	hints := []string{fmt.Sprintf("1–%d choose now    ↑↓ options    %senter answer    esc cancel", choices, tabs), "↑↓ options · " + shortTabs + finish}
	if free {
		hints = []string{
			"type answer    ↑↓←→ cursor    shift+↑↓ options    " + tabs + "enter answer    esc cancel",
			"↑↓ cursor · shift+↑↓ options · " + shortTabs + finish,
			"shift+↑↓ options · " + shortTabs + finish,
		}
	}
	var counters []string
	if total > 1 {
		hints = append(hints, shortTabs+finish)
		counters = []string{fmt.Sprintf("Question %d of %d", index+1, total), fmt.Sprintf("%d/%d", index+1, total)}
	}
	hints = append(hints, finish)
	for _, counter := range append(counters, "") {
		for _, hint := range hints {
			spare := width - uniseg.StringWidth(hint) - len(counter)
			if counter == "" && spare >= 0 {
				return hint
			}
			if spare >= 2 {
				return hint + strings.Repeat(" ", spare) + counter
			}
		}
	}
	return clipPanelText(finish, width)
}

// Decision prompts use whole-answer boundaries for Home and End.
// Kill commands still stop at the current logical line.
func (d *composer) editDecision(k key) {
	if motion, ok := selectionMotion[k]; ok {
		k = motion
	}
	switch k {
	case home, 1:
		d.edit(draftStart)
	case end, 5:
		d.edit(draftEnd)
	case left, right, wordLeft, wordRight, draftStart, draftEnd, 8, 127, del, deleteWordLeft, deleteWordRight, 2, 4, 6, 11, 21, 23:
		d.edit(k)
	default:
		if k >= 32 && k <= 0x10ffff {
			d.edit(k)
		}
	}
}
