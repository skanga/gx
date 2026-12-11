package terminal

import (
	"slices"
	"strings"

	"gx/internal/gateway"
	"gx/internal/model"
	"gx/internal/provider"
)

const inlineModelLimit = 32

// Inline matches use the catalog ID and its last path component. Ties keep
// catalog order. An anchored model can occupy the last visible slot.
func modelCompletions(catalog []provider.CatalogModel, current, query string, anchor bool) ([]slashCommand, int) {
	var buckets [11][]slashCommand
	var active slashCommand
	for _, entry := range catalog {
		id := entry.ID
		if !model.ValidModelID(id) || gateway.SafeLine(id) != id {
			continue
		}
		score := modelMatch(id, query)
		if score == 0 {
			continue
		}
		row := slashCommand{name: id}
		if id == current {
			row.description = "current"
			active = row
		}
		if len(buckets[score]) < inlineModelLimit {
			buckets[score] = append(buckets[score], row)
		}
	}
	var rows []slashCommand
	for i := len(buckets) - 1; i > 0 && len(rows) < inlineModelLimit; i-- {
		b := buckets[i]
		rows = append(rows, b[:min(len(b), inlineModelLimit-len(rows))]...)
	}
	if anchor && query == "" && active.name != "" {
		for i, row := range rows {
			if row.name == current {
				return rows, i
			}
		}
		rows[len(rows)-1] = active
		return rows, len(rows) - 1
	}
	return rows, 0
}

func inlineModel(catalog []provider.CatalogModel, id string) *provider.CatalogModel {
	for i := range catalog {
		if catalog[i].ID == id {
			return &catalog[i]
		}
	}
	return nil
}

// Catalog IDs may contain internal spaces. Match the longest whole ID
// before interpreting the remaining words as effort and speed.
func modelCommandPrefix(catalog []provider.CatalogModel, query string) (*provider.CatalogModel, string) {
	var best *provider.CatalogModel
	var tail string
	for i := range catalog {
		id := catalog[i].ID
		if id == "" || best != nil && len(id) <= len(best.ID) {
			continue
		}
		rest, ok := strings.CutPrefix(query, id)
		if ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			best, tail = &catalog[i], rest
		}
	}
	return best, tail
}

func modelCommandArgs(catalog []provider.CatalogModel, query string) []string {
	query = strings.TrimSpace(query)
	if entry, tail := modelCommandPrefix(catalog, query); entry != nil {
		return append([]string{entry.ID}, strings.Fields(tail)...)
	}
	return strings.Fields(query)
}

func inlineSpeeds(entry *provider.CatalogModel) []string {
	if entry.Capabilities == nil {
		return nil
	}
	choices := []string{"normal"}
	if entry.Fast && !entry.TokenPass {
		choices = append(choices, "fast")
	}
	if entry.Ultrafast {
		choices = append(choices, "ultrafast")
	}
	if len(choices) == 1 {
		return nil
	}
	return choices
}

// An exact ID followed by a space opens its option columns. Other multi-word
// input still searches the catalog, for example “anthropic opus”.
func (m *slashMenu) updateModelCompletions(c *composer, arg string) {
	catalog, current, wish := c.modelOptions()
	query := strings.TrimLeft(arg, " ")
	entry, tail := modelCommandPrefix(catalog, query)
	// A shorter ID may also be the first word of a longer one. Keep
	// completing the longer ID until the user enters an option column.
	if entry != nil && !m.modelFlow && strings.TrimSpace(tail) != "" {
		prefix := menuFold(query)
		if slices.ContainsFunc(catalog, func(row provider.CatalogModel) bool {
			return len(row.ID) > len(query) && strings.HasPrefix(menuFold(row.ID), prefix)
		}) {
			entry = nil
		}
	}
	m.modelPrefix, m.modelStage = "/model ", ""
	if entry == nil || tail == "" {
		m.items, m.selected = modelCompletions(catalog, current, arg, m.modelAnchor)
		if len(m.items) == 0 {
			switch {
			case m.modelCatalogFailed:
				m.modelNotice = "unable to load models"
			case catalog == nil:
				m.modelNotice = "loading models..."
			default:
				m.modelNotice = "no matching models"
			}
		}
		return
	}
	if entry.Capabilities == nil {
		return
	}
	m.modelPrefix += entry.ID + " "
	level, speed, hasLevel := strings.Cut(tail[1:], " ")
	if !hasLevel {
		if len(entry.Efforts) == 0 {
			return
		}
		m.modelStage = "effort"
		m.items, m.selected = effortCompletions(append([]string{"auto"}, entry.Efforts...), wish, level, true)
		if len(m.items) == 0 {
			m.modelNotice = "no matching effort"
		}
		return
	}
	parsed, err := model.ParseEffort(level)
	if err != nil || parsed != "auto" && !slices.Contains(entry.Efforts, parsed) {
		return
	}
	choices := inlineSpeeds(entry)
	if len(choices) == 0 {
		return
	}
	m.modelStage = "speed"
	m.modelPrefix += level + " "
	for _, label := range choices {
		if menuMatch(speed, 1, label) == 0 {
			continue
		}
		m.items = append(m.items, slashCommand{name: label})
		if strings.EqualFold(label, speed) || speed == "" && label == "fast" {
			m.selected = len(m.items) - 1
		}
	}
	if len(m.items) == 0 {
		m.modelNotice = "no matching mode"
	}
}

func (c *composer) completeModelKey(k key) bool {
	m := &c.slash
	row := m.items[m.selected].name
	line := m.modelPrefix + row
	// An untouched suggested level represents the saved preference. A model
	// may run at high today while the user still wants max where available.
	keep := m.modelStage == "speed" && m.keepModelEffort
	if m.modelStage == "effort" && k != '\t' && !m.explicitModelEffort {
		keep = m.items[m.selected].description == "current" && strings.TrimLeft(string(c.text), " \t") == m.modelPrefix
	}
	if k == '\t' {
		c.set(line)
		c.slash.modelFlow = true
		c.slash.update(c)
		c.slash.keepModelEffort = keep
		return true
	}
	if m.modelStage != "speed" {
		catalog, _, _ := c.modelOptions()
		id := row
		if m.modelStage == "effort" {
			id = strings.TrimSuffix(strings.TrimPrefix(m.modelPrefix, "/model "), " ")
		}
		entry := inlineModel(catalog, id)
		if entry != nil && entry.Capabilities != nil {
			speed := len(inlineSpeeds(entry)) > 0
			effort := m.modelStage == "" && len(entry.Efforts) > 0
			if speed || effort {
				if m.modelStage == "" && !effort {
					line += " auto"
				}
				c.set(line + " ")
				c.slash.modelFlow = true
				c.slash.update(c)
				c.slash.keepModelEffort = keep
				return true
			}
		}
	}
	c.set(line)
	c.slash.keepModelEffort = keep
	return false
}

func (c *composer) backModelColumn() bool {
	m := &c.slash
	catalog, _, _ := c.modelOptions()
	entry, tail := modelCommandPrefix(catalog, strings.TrimPrefix(m.modelPrefix, "/model "))
	if entry == nil {
		return false
	}
	explicit := m.modelStage == "speed" && !m.keepModelEffort
	level := strings.TrimSpace(tail)
	line := "/model " + entry.ID
	if m.modelStage == "speed" {
		if entry.Capabilities != nil && len(entry.Efforts) > 0 {
			line += " "
		}
	}
	c.set(line)
	c.slash.modelFlow = true
	c.slash.update(c)
	c.slash.explicitModelEffort = explicit
	for i, row := range c.slash.items {
		if row.name == level || row.name == "default" && level == "auto" {
			c.slash.selected = i
			break
		}
	}
	return true
}
