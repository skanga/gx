package terminal

import (
	"context"
	"errors"
	"fmt"
	"gx/internal/googleauth"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gx/internal/gateway"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

type pickerItem struct {
	text, id, search, modelName string
	facts                       modelFactCells
	skill                       *workspace.Skill
	savedSession                *session.Summary
}
type sessionPicker struct {
	modelClient                          *provider.Client
	modelCurrent                         string
	modelEntries                         []provider.CatalogModel
	retryCatalogAt                       time.Time
	skillSource                          int
	modelTabs                            []string
	modelTab, modelFirst, modelPassCount int
	modelWidths                          map[string]modelColumns
	catalogNotice                        string
	skillLayout                          skillMenuLayout
	forkQuestion                         int
	fork                                 forkLayout
	localRows, globalRows                []pickerItem
	queryEditor                          *composer
	resumeSource                         resumeSource
	resumeLoader                         *resumeCatalogLoader
	resumeLoaded                         time.Time
	resumeLoadError                      error
	allWorkspaces                        bool
	openingID                            string
	openingLit                           bool
	resumeFailure                        string
	resumeFirst, resumePageSize          int
	resumeMatches                        []pickerItem
	resumeColumns                        resumeColumns
	loading                              bool
	login                                bool
	label                                string
	items                                []pickerItem
	all                                  []pickerItem // resume candidates, in last-active order
	query                                string
	selected                             int
	previous                             *sessionPicker
	candidate                            provider.CatalogModel
	effort                               string
	childSpeed                           string
	currentEffortIndex, effortFirst      int
}

func (t *Terminal) openResumePicker(allWorkspaces bool, loader *resumeCatalogLoader) *sessionPicker {
	p := &sessionPicker{label: "Resume", allWorkspaces: allWorkspaces, localRows: []pickerItem{}, globalRows: []pickerItem{}, resumeSource: resumeSource{t.Storage, t.launchDirectory(), t.Agent.Session.ID()}, resumeLoader: loader}
	height := 0
	if t.raw {
		_, height, _ = t.size()
	}
	p.resumePageSize = resumePageLimit(height)
	p.selectResumeScope()
	p.filter("")
	scope := "Current workspace. Tab for all workspaces"
	if allWorkspaces {
		scope = "All workspaces. Tab for current workspace"
	}
	t.print("Resume a session. " + scope + ", type to filter, Enter to resume, Esc or Ctrl-C to cancel.\n")
	p.showRows(t)
	return p
}
func resumeWorkspace(s *session.Summary) string {
	if s.Workspace != "" {
		return s.Workspace
	}
	if s.Origin != "" {
		return s.Origin
	}
	return "(unknown workspace)"
}

// Keep catalog order. A literal match anywhere in the current scope suppresses
// word and subsequence matches, even when the latter are more recent.
func (p *sessionPicker) filterResume(query string) {
	p.resumeColumns = resumeColumns{}
	// fx stores a 256-byte search prefix separately from the editable draft.
	query = query[:min(len(query), 256)]
	if strings.Trim(query, " \t\r\n") == "" {
		p.resumeMatches = p.all
		p.loadResumePage()
		return
	}
	// A literal match excludes every fuzzy match, so defer word and
	// subsequence scoring until we know the catalog has no literal hit.
	q := menuFold(strings.Trim(query, " \t\r\n"))
	p.resumeMatches = nil
	for i := range p.all {
		s := p.all[i].savedSession
		if strings.Contains(menuFold(s.Title), q) || strings.Contains(menuFold(resumeWorkspace(s)), q) ||
			(s.Preview != nil && strings.Contains(menuFold(*s.Preview), q)) {
			p.resumeMatches = append(p.resumeMatches, p.all[i])
		}
	}
	if len(p.resumeMatches) == 0 {
		for i := range p.all {
			s := p.all[i].savedSession
			preview := ""
			if s.Preview != nil {
				preview = *s.Preview
			}
			if menuMatch(q, 1, s.Title, resumeWorkspace(s), preview) > 0 {
				p.resumeMatches = append(p.resumeMatches, p.all[i])
			}
		}
	}
	p.loadResumePage()
}

func resumePageLimit(height int) int { return max(10, height-7) }

func (p *sessionPicker) hasMoreSessions() bool {
	return len(p.resumeMatches) > len(p.items)
}

// Local pages can expand immediately. Once those are exhausted, the
// catalog worker may still be merging older sessions into the list.
func (p *sessionPicker) loadingMoreSessions() bool {
	return len(p.items) > 0 && !p.hasMoreSessions() && p.resumeLoaded.IsZero() &&
		p.resumeLoader != nil && p.resumeLoader.result != nil
}

func (p *sessionPicker) onLoadingRow() bool {
	return p.selected == len(p.items) && p.loadingMoreSessions()
}

func (p *sessionPicker) loadResumePage() {
	count := min(len(p.items)+max(10, p.resumePageSize), len(p.resumeMatches))
	p.items = p.resumeMatches[:count]
}

func (p *sessionPicker) showRows(t *Terminal) {
	if t.raw {
		return
	}
	if p.label == "Resume" && p.resumeLoadError != nil {
		t.print("Unable to list saved sessions: " + gateway.SafeLine(p.resumeLoadError.Error()) + "\n")
	}
	if p.label == "Fork" {
		render := func(width int) string { return forkPickerRows(p.items, width) }
		t.mu.Lock()
		defer t.mu.Unlock()
		t.printWithLayoutLocked(render(t.display.width), render)
		return
	}
	if p.label == "Model" {
		if p.catalogNotice != "" {
			t.print(p.catalogNotice + "\n")
		}
		cols := p.modelColumns(70, false)
		for i, item := range p.items {
			t.print(fmt.Sprintf("  %d  %s\n", i+1, cols.row(item)))
		}
		return
	}
	for i, item := range p.items {
		c := composer{}
		c.set(item.text)
		c.cursor = 0
		label, _ := c.viewport(70)
		t.print(fmt.Sprintf("  %d  %s\n", i+1, label))
	}
	if p.hasMoreSessions() {
		t.print(fmt.Sprintf("  %d  ↓ Load more\n", len(p.items)+1))
	}
}
func (p *sessionPicker) filter(query string) {
	p.query = query
	p.selected = 0
	p.items = nil
	if p.queryEditor != nil && string(p.queryEditor.text) != query {
		p.queryEditor.setDraft(query)
	}
	if p.label == "Resume" {
		p.resumeFailure = ""
		p.resumeFirst = 0
		p.filterResume(query)
		if p.resumeLoader != nil {
			p.resumeLoader.request(p)
		}
		return
	}
	if p.label == "Effort" || p.label == "Reasoning" || p.label == "Speed" {
		p.effortFirst = 0
		if p.label == "Effort" && strings.Trim(query, " \t\r\n") == "" {
			p.items = p.all
			p.selected = p.currentEffortIndex
			return
		}
		var matches menuFilter[pickerItem]
		for _, item := range p.all {
			matches.add(item, query, 1, item.search)
		}
		p.items = matches.rows
		return
	}
	if p.label == "Model" || p.label == "Skills" {
		var buckets [21][]pickerItem
		target, _ := p.modelQuery()
		if p.label == "Model" {
			// Only the catalog filter is bounded. Keep the entire editable
			// draft for cursor motion and explicit model commands.
			query = query[:min(len(query), 256)]
			p.modelFirst = 0
		}

		for _, item := range p.all {
			var score int
			if p.label == "Skills" {
				if p.skillSource != 0 && skillSource(*item.skill) != skillSources[p.skillSource] {
					continue
				}
				score = skillScore(*item.skill, query)
			} else {
				if p.modelTab != 0 && modelProviderTab(item.id) != p.modelTabs[p.modelTab] {
					continue
				}
				if target != nil {
					if target.ID == item.id {
						p.items = append(p.items, item)
					}
					continue
				}
				base := item.id[strings.LastIndexByte(item.id, '/')+1:]
				if item.modelName != "" && item.modelName != item.id {
					score = menuMatch(query, 3, item.modelName, item.id, base)
				} else {
					score = menuMatch(query, 3, item.id, base, "")
				}
			}
			if score > 0 {
				buckets[score] = append(buckets[score], item)
			}
		}
		for i := len(buckets) - 1; i > 0; i-- {
			p.items = append(p.items, buckets[i]...)
		}
		if p.label == "Skills" {
			p.skillLayout.reset()
			p.skillLayout.first = 0
			for _, item := range p.items {
				p.skillLayout.add(*item.skill)
			}
		}
		return
	}
	needle := strings.ToLower(query)
	for _, item := range p.all {
		if strings.Contains(item.search, needle) {
			p.items = append(p.items, item)
		}
	}
}
func (p *sessionPicker) prefix() string {
	if p.label == welcomeLabel {
		return welcomeLabel
	}
	if p.forkQuestion > 0 {
		label := "subagents"
		if p.forkQuestion == 1 {
			label = "subagent"
		}
		return fmt.Sprintf("Bring %d %s into the fork? [Y/n] ", p.forkQuestion, label)
	}
	if p.label == "Resume" && len(p.items) == 0 && p.resumeLoaded.IsZero() && p.resumeLoader != nil && p.resumeLoader.result != nil {
		return "Resume> "
	}
	if p.onLoadingRow() {
		return "Resume> "
	}
	index := 0
	if len(p.items) > 0 {
		index = p.selected + 1
	}
	label := p.label
	if p.modelTab != 0 {
		label += " · " + p.modelTabs[p.modelTab]
	}
	if label == "Skills" && p.skillSource != 0 {
		label += " · " + skillSources[p.skillSource]
	}
	return fmt.Sprintf("%s [%d/%d]> ", label, index, len(p.items))
}
func (t *Terminal) drawPicker(p *sessionPicker, prefix string) {
	var selected composer
	if t.raw && p.label == "Fork" {
		if p.forkQuestion > 0 {
			prefix = "Fork [Y/n]> "
		}
		t.drawComposer(prefix, &selected, p)
		return
	}
	if p.label == welcomeLabel {
		t.drawComposer(prefix, &selected, p)
		return
	}
	if (p.label == "Skills" || p.label == "Model" || p.label == "Effort") && t.raw {
		t.drawComposer(prefix, p.searchEditor(), p)
		return
	}
	if t.raw && p.forkQuestion == 0 {
		text := "No matches"
		if p.label == "Resume" && len(p.items) == 0 {
			text = p.resumeStateText()
		} else if p.loading {
			text = "Loading models…"
		}
		if p.onLoadingRow() {
			text = "↓ Loading more…"
		} else if len(p.items) > 0 {
			text = p.items[p.selected].text
		}
		if p.query != "" {
			text = p.query + " → " + text
		}
		if p.childSpeed != "" {
			text += " · " + p.candidate.ID
			if p.childSpeed != "normal" {
				text += " · ⚡︎ " + p.childSpeed
			}
		}
		selected.set(text)
		selected.cursor = 0
		if p.label == "Resume" {
			editor := p.searchEditor()
			selected.cursor = editor.cursor
			selected.anchor = editor.anchor
			selected.selecting = editor.selecting
		}
	}
	if t.raw {
		t.drawComposer(prefix, &selected, p)
		return
	}
	t.draw(prefix, &selected)
}

func (p *sessionPicker) editsQuery() bool {
	return p.label == "Resume" || p.label == "Model" || p.label == "Skills" || p.label == "Effort"
}

func (p *sessionPicker) searchEditor() *composer {
	if p.queryEditor == nil {
		p.queryEditor = &composer{}
		p.queryEditor.setDraft(p.query)
	}
	return p.queryEditor
}

// Horizontal movement edits the search. Vertical movement stays with the
// results, even while a portion of the search text is selected.
func (p *sessionPicker) editQuery(ev inputEvent) bool {
	if !ev.pasted {
		switch ev.key {
		case up, down, selectUp, selectDown, pageUp, pageDown, selectPageUp, selectPageDown, '\t', backTab, '\n', '\r':
			return false
		}
	}
	editor := p.searchEditor()
	if ev.pasted {
		editor.insertAtSelection([]rune(ev.line), nil)
	} else {
		editor.edit(ev.key)
	}
	if q := string(editor.text); q != p.query {
		p.filter(q)
	}
	return true
}

func (p *sessionPicker) input(ev inputEvent) (bool, error) {
	if p.editsQuery() && !ev.submit && p.editQuery(ev) {
		return false, nil
	}
	if ev.pasted {
		if p.all != nil {
			p.filter(p.query + ev.line)
		}
		return false, nil
	}
	if ev.submit {
		if s := strings.TrimSpace(ev.line); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil && p.all != nil {
				p.filter(s)
				return false, nil
			}
			if err == nil && p.hasMoreSessions() && n == len(p.items)+1 {
				p.selected = len(p.items)
				p.resumeFailure = ""
				p.loadResumePage()
				return false, nil
			}
			if err != nil || n < 1 || n > len(p.items) {
				return false, fmt.Errorf("choose a number from 1 to %d", len(p.items))
			}
			p.selected = n - 1
		}
	} else {
		previous := p.selected
		switch ev.key {
		case backTab, '\t':
			direction := 1
			if ev.key == backTab {
				direction = -1
			}
			switch p.label {
			case "Model":
				p.cycleModelProvider(direction)
			case "Skills":
				p.cycleSkillSource(direction)
			case "Resume":
				p.allWorkspaces = !p.allWorkspaces
				p.selectResumeScope()
				p.filter(p.query)
			}
		case up, down, selectUp, selectDown, pageUp, pageDown, selectPageUp, selectPageDown:
			if ev.key == selectUp || ev.key == selectDown {
				if !p.editsQuery() {
					return false, nil
				}
				ev.key = selectionMotion[ev.key]
			}
			p.resumeFailure = ""
			step := verticalDelta(ev.key, ev.pageRows)
			if p.label == "Effort" && len(p.items) > 0 {
				n := len(p.items)
				p.selected = (p.selected + step%n + n) % n
			} else if p.label == "Model" || p.label == "Reasoning" || p.label == "Speed" {
				p.selected = wrapSelection(p.selected, step, len(p.items))
			} else if p.loadingMoreSessions() {
				p.selected = max(0, min(len(p.items), p.selected+step))
			} else if step > 0 && p.hasMoreSessions() && p.selected+step >= len(p.items)-1 {
				p.selected = min(len(p.items), p.selected+step)
				p.loadResumePage()
			} else {
				p.selected = max(0, min(len(p.items)-1, p.selected+step))
			}
		case home:
			p.selected = 0
		case end:
			if p.hasMoreSessions() {
				p.selected = len(p.items)
				p.loadResumePage()
			} else {
				p.selected = max(0, len(p.items)-1)
			}
		case 8, 127:
			q := []rune(p.query)
			if len(q) > 0 {
				p.filter(string(q[:len(q)-1]))
			}
		case '\n', '\r':
		default:
			if p.all != nil && unicode.IsPrint(rune(ev.key)) {
				p.filter(p.query + string(rune(ev.key)))
			}
		}
		if previous != p.selected {
			p.resumeFailure = ""
		}
		if ev.key != '\n' && ev.key != '\r' {
			return false, nil
		}
	}
	if p.onLoadingRow() {
		return false, nil
	}
	if p.loading || len(p.all) == 0 && !p.retryCatalogAt.IsZero() {
		return false, nil
	}
	if len(p.items) == 0 {
		if p.label == "Resume" || p.label == "Effort" || p.label == "Skills" && !ev.submit {
			return false, nil
		}
		return false, errors.New("no matching entries")
	}
	return true, nil
}

func (t *Terminal) modelPicker(models []provider.CatalogModel) *sessionPicker {
	client, _ := t.Agent.Provider.(*provider.Client)
	p := liveModelChoices(models, t.Model, client)
	if len(p.items) == 0 && p.retryCatalogAt.IsZero() && !t.raw {
		t.print("Provider returned no models.\n")
		return nil
	}
	instructions := "Choose a model. Type to filter, Enter to select, Ctrl-C to cancel."
	if len(p.modelTabs) > 1 {
		instructions += " Tab or Shift+Tab changes the provider filter."
	}
	t.print(instructions + "\n")
	p.showRows(t)
	return p
}

func liveModelChoices(models []provider.CatalogModel, current string, client *provider.Client) *sessionPicker {
	p := modelChoices(models, current)
	p.modelClient, p.modelCurrent, p.modelEntries = client, current, models
	if client != nil {
		p.retryCatalogAt, p.catalogNotice = client.PickerRetry()
		if p.catalogNotice == "" {
			p.catalogNotice = client.CatalogNotice()
		}
	}
	return p
}

func modelChoices(models []provider.CatalogModel, current string) *sessionPicker {
	p := &sessionPicker{label: "Model", modelTabs: []string{"All"}, all: []pickerItem{}}
	available := make(map[string]bool)
	fastModels := make(map[string]bool)
	for _, m := range models {
		if m.Capabilities != nil && m.Fast {
			fastModels[m.ID] = true
		}
	}
	var others []pickerItem
	for _, m := range models {
		if m.FastVariantOf != "" && fastModels[m.FastVariantOf] {
			continue
		}
		available[modelProviderTab(m.ID)] = true
		item := pickerItem{text: m.ID, id: m.ID, search: strings.ToLower(m.ID)}
		if m.DisplayName != "" {
			item.modelName = m.DisplayName
			item.text = m.DisplayName
		}
		if m.ID == current {
			item.text += " (current)"
		}
		item.text = gateway.SafeLine(item.text)
		item.facts = modelFacts(m)
		if item.facts[0] != "" {
			p.all = append(p.all, item)
		} else {
			others = append(others, item)
		}
	}
	p.modelPassCount = len(p.all)
	p.all = append(p.all, others...)
	for i, item := range p.all {
		if item.id == current {
			p.selected = i
			break
		}
	}
	for _, tab := range modelProviderTabs {
		if len(available) > 1 && available[tab] {
			p.modelTabs = append(p.modelTabs, tab)
		}
	}
	p.items = p.all
	return p
}

func (t *Terminal) effortLevels(catalog []provider.CatalogModel) []string {
	client, _ := t.Agent.Provider.(*provider.Client)
	return modelEffortLevels(client, t.Model, catalog)
}

func modelEffortLevels(c *provider.Client, id string, catalog []provider.CatalogModel) []string {
	levels := []string{"auto"}
	if c != nil && c.Connection != nil {
		levels = append(levels, c.Connection.ModelMetadata(id).EffortNames()...)
	}
	for _, entry := range catalog {
		if entry.ID != id || entry.Capabilities == nil {
			continue
		}
		for _, level := range entry.Efforts {
			if !slices.Contains(levels, level) {
				levels = append(levels, level)
			}
		}
		break
	}
	return levels
}

// effortCompletions preserves the model's declared order and prefers direct
// matches. Tab on the bare command anchors an empty query to the active level.
func effortCompletions(levels []string, current, query string, anchor bool) ([]slashCommand, int) {
	if len(levels) < 2 {
		return nil, 0
	}
	current = model.EffectiveEffort(levels, current)
	query = strings.TrimSpace(query)
	if level, err := model.ParseEffort(query); err == nil && level == "auto" {
		query = "default"
	}
	var rows []slashCommand
	for _, level := range levels {
		label := level
		if level == "auto" {
			label = "default"
		}
		if rank := menuMatch(query, 1, label); rank > 0 {
			row := slashCommand{name: label, rank: rank}
			if level == current {
				row.description = "current"
			}
			rows = append(rows, row)
		}
	}
	if slices.ContainsFunc(rows, func(row slashCommand) bool { return row.rank >= 3 }) {
		rows = slices.DeleteFunc(rows, func(row slashCommand) bool { return row.rank < 3 })
	}
	for i, row := range rows {
		if strings.EqualFold(query, row.name) || query == "" && anchor && row.description == "current" {
			return rows, i
		}
	}
	return rows, 0
}

// effortPicker handles direct choices and builds the menu from the same list.
func (t *Terminal) effortPicker(catalog []provider.CatalogModel, args []string, cycle bool) *sessionPicker {
	levels := t.effortLevels(catalog)
	if len(levels) == 1 {
		t.print("Model " + t.Model + " has no reasoning effort levels to choose from.\n")
		return nil
	}
	if len(args) > 0 {
		level, err := model.ParseEffort(args[0])
		if err != nil || !slices.Contains(levels, level) {
			t.print("Reasoning effort levels for " + t.Model + ": default, " + strings.Join(levels[1:], ", ") + "\n")
		} else {
			t.showEffort(level)
		}
		return nil
	}
	p := newEffortPicker(t.Model, levels, t.Agent.Session.ReasoningEffort())
	if cycle {
		t.showEffort(levels[p.nextEffortIndex()])
		return nil
	}
	if !t.raw {
		t.print("Choose reasoning effort for " + t.Model + ".\n")
	}
	p.showRows(t)
	return p
}

func (p *sessionPicker) nextEffortIndex() int {
	return (p.currentEffortIndex + 1) % len(p.all)
}

func newEffortPicker(id string, levels []string, effort string) *sessionPicker {
	p := &sessionPicker{label: "Effort", modelCurrent: id}
	current := model.EffectiveEffort(levels, effort)
	for i, level := range levels {
		label := level
		if level == "auto" {
			label = "default"
		}
		item := pickerItem{text: label, id: level, search: label}
		if current == level {
			p.selected, p.currentEffortIndex = i, i
			item.text += "  current"
		}
		p.all = append(p.all, item)
	}
	p.items = p.all
	return p
}

// A complete model command can be pasted into the catalog while the original
// prompt is set aside. Keep multi-word model names intact during filtering.
func (p *sessionPicker) modelQuery() (*provider.CatalogModel, string) {
	if p.label != "Model" {
		return nil, ""
	}
	query := strings.TrimSpace(p.query)
	query = strings.TrimSpace(strings.TrimPrefix(query, "/model "))
	entry, tail := modelCommandPrefix(p.modelEntries, query)
	args := strings.Fields(tail)
	if entry == nil || len(args) == 0 {
		return nil, ""
	}
	// A prefix of a longer model name is still a search.
	if level, err := model.ParseEffort(args[0]); err != nil || level != "auto" && (entry.Capabilities == nil || !slices.Contains(entry.Efforts, level)) {
		return nil, ""
	}
	return entry, query
}

// advanceModelPicker keeps the draft local until the last applicable stage.
func (t *Terminal) advanceModelPicker(p *sessionPicker, client *provider.Client) *sessionPicker {
	if entry, query := p.modelQuery(); entry != nil && p.items[p.selected].id == entry.ID {
		id, effort, fast, ultra, err := typedModelChoice(client, p.modelEntries, modelCommandArgs(p.modelEntries, query))
		if err != nil {
			t.print(err.Error() + "\n")
			return p
		}
		t.applyModelSpeed(client, id, effort, fast, ultra)
		return nil
	}
	current := model.TurnSelection{Effort: t.Agent.Session.ReasoningEffort(), Fast: t.Agent.Session.FastMode(t.FastOverride, t.fastDefault), Ultrafast: t.ultrafastMode()}
	next, picked := t.nextModelStage(p, current)
	if next == nil {
		var fast *bool
		if p.label == "Speed" {
			fast = &picked.Fast
		}
		t.applyModelSpeed(client, picked.Model, picked.Effort, fast, picked.Ultrafast)
	}
	return next
}

func (t *Terminal) nextModelStage(p *sessionPicker, current model.TurnSelection) (*sessionPicker, model.TurnSelection) {
	choice := p.items[p.selected].id
	candidate, effort := p.candidate, p.effort
	if p.label == "Model" {
		for _, entry := range p.modelEntries {
			if entry.ID == choice {
				candidate = entry
				break
			}
		}
		if candidate.Capabilities != nil && len(candidate.Efforts) > 0 {
			levels := []string{"auto"}
			for _, level := range candidate.Efforts {
				if !slices.Contains(levels, level) {
					levels = append(levels, level)
				}
			}
			return t.modelStage(p, candidate, "Reasoning", levels, model.EffectiveEffort(levels, current.Effort), ""), model.TurnSelection{}
		}
	} else if p.label == "Reasoning" {
		effort = pickedModelEffort(&candidate, current.Effort, choice, strings.TrimSpace(p.query) == "")
	}
	if p.label != "Speed" {
		if choices := inlineSpeeds(&candidate); len(choices) > 0 {
			return t.modelStage(p, candidate, "Speed", choices, current.Speed(), effort), model.TurnSelection{}
		}
	}
	return nil, model.TurnSelection{Model: candidate.ID, Effort: effort, Fast: p.label == "Speed" && choice == "fast", Ultrafast: p.label == "Speed" && choice == "ultrafast"}
}

func (t *Terminal) applyModel(client *provider.Client, id, effort string, fast *bool) {
	t.applyModelSpeed(client, id, effort, fast, false)
}

func speedChange(before, after model.TurnSelection) (key string, enabled bool) {
	if before.Speed() == after.Speed() {
		return "", false
	}
	switch {
	case after.Ultrafast:
		return "ultrafast_mode", true
	case after.Fast:
		return "fast_mode", true
	case before.Ultrafast:
		return "ultrafast_mode", false
	default:
		return "fast_mode", false
	}
}

func (t *Terminal) applyModelSpeed(client *provider.Client, id, effort string, fast *bool, ultra bool) {
	oldModel := t.Model
	switchModel := func() error {
		return t.checkModelSwitch("PreModelSwitch", oldModel, id, func() error {
			if t.Model != oldModel || t.Agent.Provider != client {
				return errors.New("The active model changed. Select the model again.")
			}
			if err := t.commitModel(client, id, effort, fast, ultra); err != nil {
				return err
			}
			return t.checkModelSwitch("PostModelSwitch", oldModel, id, func() error { return nil })
		})
	}
	checkSpeed := func() error {
		if fast != nil || ultra {
			before := model.TurnSelection{Ultrafast: t.ultrafastMode(), Fast: t.Agent.Session.FastMode(t.FastOverride, t.fastDefault)}
			after := model.TurnSelection{Ultrafast: ultra, Fast: fast != nil && *fast}
			if key, enabled := speedChange(before, after); key != "" {
				return t.changeSpeed(key, !enabled, enabled, switchModel)
			}
		}
		return switchModel()
	}
	var err error
	if effort == "" {
		err = checkSpeed()
	} else {
		oldEffort := t.Agent.Session.ReasoningEffort()
		if oldEffort == "" {
			oldEffort = "auto"
		}
		err = t.changeSetting("effort", "effort", oldEffort, effort, "setting", checkSpeed)
	}
	if err != nil {
		t.print(err.Error() + "\n")
	}
}

func (t *Terminal) commitModel(client *provider.Client, id, effort string, fast *bool, ultra bool) error {
	wasUltra := t.ultrafastMode()
	oldModel := t.Model
	binding := profile.FastBinding(client.ConnectionID(), id)
	var selectedUltra *bool
	if ultra || wasUltra && (oldModel != id || fast != nil) {
		selectedUltra = &ultra
	}
	if err := t.Agent.Session.SetModelSpeed(client.SessionConnectionID(), id, effort, fast, selectedUltra, binding); err != nil {
		return err
	}
	client.SelectModel(id)
	t.modelCommits++
	t.Model = id
	if oldModel != id || fast != nil {
		t.UltrafastOverride = nil
		t.publishSpeedDefaults()
	}
	t.refreshContextLabel()
	savedFast := fast
	if t.temporaryModel(id) {
		savedFast = nil
	}
	if err := profile.SaveModelSelection(t.Storage, client.ConnectionID(), id, effort, savedFast); err != nil {
		t.print("Could not save the default model: " + err.Error() + "\n")
	} else {
		t.profileModel = id
		if savedFast != nil {
			t.applySavedFast(*savedFast)
		}
	}
	if selectedUltra != nil {
		if err := t.saveUltrafastDefault(ultra, false); err != nil {
			t.print(err.Error() + "\n")
		}
	}
	if fast != nil {
		t.FastOverride = nil
		t.publishSpeedDefaults()
	}
	if err := t.Agent.Session.TrackLive(id); err != nil {
		t.print(err.Error() + "\n")
	}
	t.print("Model: " + id + "\n")
	t.playSound("click")
	return nil
}

func (t *Terminal) modelStage(parent *sessionPicker, candidate provider.CatalogModel, label string, choices []string, current, effort string) *sessionPicker {
	p := &sessionPicker{previous: parent, label: label, candidate: candidate, effort: effort}
	for i, id := range choices {
		text := id
		if id == "auto" {
			text = "default"
		}
		item := pickerItem{id: id, text: text, search: text}
		if label == "Speed" && (id == "fast" || id == "ultrafast") {
			item.text += " · ⚡︎"
		}
		if current == id {
			p.selected = i
		}
		p.all = append(p.all, item)
	}
	p.items = p.all
	t.print(label + " for " + candidate.ID + ". Left goes back, Ctrl-C cancels.\n")
	p.showRows(t)
	return p
}

// Accepting the suggested level keeps a portable preference such as max.
// Typing the level explicitly saves it even if it matches the suggestion.
func pickedModelEffort(entry *provider.CatalogModel, wish, level string, untouched bool) string {
	if untouched && entry != nil && entry.Capabilities != nil && model.EffectiveEffort(entry.Efforts, wish) == level {
		return wish
	}
	return level
}

func (t *Terminal) typedModel(client *provider.Client, catalog []provider.CatalogModel, query string, keepEffort bool) {
	id, effort, fast, ultra, err := typedModelChoice(client, catalog, modelCommandArgs(catalog, query))
	if err != nil {
		t.print(err.Error() + "\n")
		return
	}
	if keepEffort {
		effort = pickedModelEffort(inlineModel(catalog, id), t.Agent.Session.ReasoningEffort(), effort, true)
	}
	t.applyModelSpeed(client, id, effort, fast, ultra)
}

func typedModelChoice(client *provider.Client, catalog []provider.CatalogModel, args []string) (string, string, *bool, bool, error) {
	const usage = "usage: /model <id> <effort> [normal|fast|ultrafast]"
	if len(args) == 0 {
		return "", "", nil, false, errors.New(usage)
	}
	id := args[0]
	if len(id) > 1024 || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		return "", "", nil, false, errors.New("Invalid model ID.")
	}
	if len(args) == 1 {
		best := 0
		for _, entry := range catalog {
			if score := modelMatch(entry.ID, args[0]); score > best {
				best = score
				id = entry.ID
			}
		}
		return id, "", nil, false, nil
	}
	var caps provider.Capabilities
	if client.Connection != nil {
		caps.Efforts = client.Connection.ModelMetadata(id).EffortNames()
	}
	for _, entry := range catalog {
		if entry.ID == id && entry.Capabilities != nil {
			caps = *entry.Capabilities
			break
		}
	}
	effort, err := model.ParseEffort(args[1])
	if err != nil || (effort != "auto" && !slices.Contains(caps.Efforts, effort)) || len(args) > 3 {
		return "", "", nil, false, errors.New(usage)
	}
	var enabled, ultra bool
	if len(args) == 3 {
		speed := strings.ToLower(args[2])
		if !(speed == "ultrafast" && caps.Ultrafast || speed == "fast" && caps.Fast || speed == "normal" && (caps.Fast || caps.Ultrafast)) {
			return "", "", nil, false, errors.New(usage)
		}
		enabled = speed == "fast"
		ultra = speed == "ultrafast"
	}
	var fast *bool
	if caps.Fast || caps.Ultrafast {
		fast = &enabled
	}
	return id, effort, fast, ultra, nil
}

func (t *Terminal) providerNames() []string {
	if len(t.ProviderNames) == 0 {
		return []string{"chat", "codex", "gateway", "google", "grok", "copilot", "anthropic"}
	}
	return t.ProviderNames
}

func (t *Terminal) providerPicker(names []string, current string, sources map[string]string) *sessionPicker {
	p := &sessionPicker{label: "Provider"}
	for i, id := range names {
		text := id
		if id == "gateway" {
			text = "vercel"
		}
		search := text + " " + id
		if source := sources[id]; source != "" {
			text += " · " + source
		}
		if id == current {
			text += " (current)"
			p.selected = i
		}
		p.all = append(p.all, pickerItem{id: id, text: text, search: search})
	}
	p.items = p.all
	t.print("Choose a provider for this conversation.\n")
	p.showRows(t)
	return p
}

func (t *Terminal) googleCredentialPicker(target, active *provider.Client) *sessionPicker {
	email, _ := googleauth.ConnectedEmail()
	key := target.APIKey != ""
	if !key {
		status, err := gateway.GeminiKeyStatus(context.Background())
		key = err == nil && status != "missing"
	}
	p := &sessionPicker{label: "Google credential"}
	if email != "" {
		label := "Google AI Ultra plan · " + email
		p.all = append(p.all, pickerItem{id: profile.GoogleSubscription, text: label, search: strings.ToLower(label)})
	}
	if key {
		p.all = append(p.all, pickerItem{id: profile.GeminiAPIKey, text: "Gemini API key", search: "gemini api key"})
	}
	current := active != nil && active.Protocol == "google" && active.Connection == nil
	if current {
		target = active
	}
	status := target.LocalAuth()
	if status.Help == "" && len(p.all) > 0 {
		if key && status.Source != "Google AI Ultra plan" {
			p.selected = len(p.all) - 1
		}
		if current {
			p.all[p.selected].text += " · current"
		}
	}
	p.all = append(p.all,
		pickerItem{id: "google_login", text: "Sign in with Google (AI Ultra)", search: "sign in with google plan"},
		pickerItem{id: "gemini_setup", text: "Paste Gemini API key", search: "paste gemini api key"},
	)
	p.items = p.all
	p.showRows(t)
	return p
}

func (t *Terminal) teamPicker(teams *gateway.TeamSelection) *sessionPicker {
	p := &sessionPicker{label: "Team", selected: teams.Current}
	for _, team := range teams.Teams {
		label := team.Name + " (" + team.Slug + ")"
		if mark := team.AccessLabel(); mark != "" {
			label += " · " + mark
		}
		p.all = append(p.all, pickerItem{id: team.ID, text: label, search: strings.ToLower(label + " " + team.ID)})
	}
	p.items = p.all
	t.print("Select a Vercel team for AI Gateway.\n")
	p.showRows(t)
	return p
}
