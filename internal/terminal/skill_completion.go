package terminal

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"

	"gx/internal/model"
	"gx/internal/workspace"
)

// An episode starts at a dollar sign and lasts until the cursor leaves that
// token. Hold its catalog so filtering does not read the disk per keystroke.
type inlineSkills struct {
	start         int
	pasted        bool
	catalog       []workspace.Skill
	matches       []workspace.Skill
	selected      int
	layout        skillMenuLayout
	source        int
	anyMatches    bool
	dismissed     bool
	completion    *workspace.Skill
	suffix        string
	suffixVisible bool
}

func sameSkillBinding(a, b boundSkill) bool {
	return a.start == b.start && a.ownsSpace == b.ownsSpace && a.skill.Name == b.skill.Name && a.skill.Path == b.skill.Path
}

func (c *composer) validSkillEnd(end int) bool {
	if end >= len(c.text) {
		return end == len(c.text)
	}
	r := c.text[end]
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
}

// Map bindings across expanded paste blocks and renumbered image markers.
func (c *composer) skillSpans(line string) []model.SkillSpan {
	if len(c.bound) == 0 {
		return nil
	}
	bindings := make(map[int]boundSkill, len(c.bound))
	for _, b := range c.bound {
		if c.validSkillEnd(b.end()) {
			bindings[b.start] = b
		}
	}
	var spans []model.SkillSpan
	text, _ := c.projectDraft(func(index, offset int) {
		if b, ok := bindings[index]; ok {
			spans = append(spans, model.SkillSpan{Start: offset, Name: b.skill.Name, Path: b.skill.Path, OwnsSpace: b.ownsSpace})
		}
	})
	if text != line {
		return nil
	}
	return spans
}

// Restore exact-source selection when a queued or forked prompt returns to the editor.
func (c *composer) restoreSkillSpans(m model.Message) {
	byOffset := make(map[int]model.SkillSpan, len(m.SkillSpans))
	for _, span := range m.SkillSpans {
		if span.Path != "" && span.Matches(m.Content) {
			byOffset[span.Start] = span
		}
	}
	var restored []boundSkill
	text, _ := c.projectDraft(func(index, offset int) {
		if span, ok := byOffset[offset]; ok {
			b := boundSkill{start: index, skill: workspace.Skill{Name: span.Name, Path: span.Path}, ownsSpace: span.OwnsSpace}
			if b.end() <= len(c.text) && string(c.text[index:b.end()]) == "$"+span.Name && c.validSkillEnd(b.end()) {
				restored = append(restored, b)
			}
		}
	})
	if text == m.Content {
		c.bound = restored
	}
}

func (c *composer) selectedSkills() []workspace.Skill {
	var result []workspace.Skill
	for _, b := range c.bound {
		if !c.validSkillEnd(b.end()) {
			continue
		}
		result = append(result, b.skill)
	}
	return result
}

func (c *composer) inlineStart() int {
	if c.cursor != len(c.text) || len(c.text) == 0 || c.text[0] == '/' {
		return -1
	}
	start := -1
	for i := c.cursor - 1; i >= 0; i-- {
		r := c.text[i]
		if r == '$' {
			if i == 0 || c.text[i-1] != '\\' {
				start = i
			}
			break
		}
		if !skillQueryRune(r) {
			break
		}
	}
	if start >= 0 && workspace.InsideFileMention(string(c.text), len(string(c.text[:start]))) {
		return -1
	}
	return start
}

func skillQueryRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || menuDigit(r) || strings.ContainsRune("_.:-", r)
}

func (c *composer) skillQueryEnd(start int) int {
	end := start + 1
	for end < len(c.text) && skillQueryRune(c.text[end]) {
		end++
	}
	return end
}

// A paste may insert a mention anywhere in the draft. Preserve a visible
// menu if its anchor survived the paste. Otherwise open the first matching
// mention introduced by this paste, skipping file references.
func (c *composer) pastedSkills(start, replacedEnd int) {
	end := c.cursor
	if c.limitRejected {
		return
	}
	if len(c.text) == 0 || c.text[0] == '/' {
		c.inline = nil
		return
	}
	if start >= end {
		return
	}
	p := c.inline
	var catalog []workspace.Skill
	if p != nil {
		catalog = p.catalog
		if replacedEnd <= p.start {
			p.start += end - replacedEnd
		} else if start <= p.start {
			p = nil
		}
		if p != nil && !p.dismissed && p.start < len(c.text) && c.text[p.start] == '$' {
			p.filter(string(c.text[p.start+1 : c.skillQueryEnd(p.start)]))
			if p.anyMatches {
				p.pasted = true
				return
			}
		}
	}
	c.inline = nil
	if !slices.Contains(c.text[start:end], '$') {
		return
	}
	for i := range workspace.SkillSigils(string(c.text), start, end) {
		tokenEnd := c.skillQueryEnd(i)
		if tokenEnd == i+1 {
			continue
		}
		if catalog == nil {
			catalog = c.loadSkills()
			if len(catalog) == 0 {
				return
			}
		}
		candidate := &inlineSkills{start: i, pasted: true, catalog: catalog}
		candidate.filter(string(c.text[i+1 : tokenEnd]))
		if candidate.anyMatches {
			c.inline = candidate
			return
		}
	}
}

func (c *composer) updateInline() {
	start := c.inlineStart()
	if start < 0 {
		c.inline = nil
		return
	}
	if c.inline == nil || c.inline.start != start {
		c.inline = &inlineSkills{start: start, catalog: c.loadSkills()}
	}
	if !c.inline.dismissed {
		c.inline.pasted = false
		c.inline.filter(string(c.text[start+1:]))
	}
}

func (p *inlineSkills) filter(typed string) {
	query := menuFold(typed)
	p.completion, p.suffix, p.suffixVisible = nil, "", false
	p.matches = p.matches[:0]
	p.anyMatches = false
	p.layout.reset()
	if strings.ContainsAny(query, ".:") && !slices.ContainsFunc(p.catalog, func(s workspace.Skill) bool {
		return strings.Contains(menuFold(s.Name), query)
	}) {
		p.selected = 0
		return
	}
	var buckets [21][]workspace.Skill
	for i, s := range p.catalog {
		inSource := p.source == 0 || skillSource(s) == skillSources[p.source]
		if inSource && p.completion == nil && typed != "" && len(s.Name) > len(typed) && strings.HasPrefix(menuFold(s.Name), query) {
			p.completion = &p.catalog[i]
			p.suffix = s.Name[len(typed):]
		}
		score := skillScore(s, query)
		if score > 0 {
			p.anyMatches = true
			if inSource {
				buckets[score] = append(buckets[score], s)
			}
		}
	}
	for i := len(buckets) - 1; i > 0; i-- {
		slices.SortStableFunc(buckets[i], func(a, b workspace.Skill) int { return cmp.Compare(a.MenuGroup(), b.MenuGroup()) })
		p.matches = append(p.matches, buckets[i]...)
	}
	for _, s := range p.matches {
		p.layout.add(s)
	}
	p.selected = max(0, min(p.selected, len(p.matches)-1))
}

func skillScore(s workspace.Skill, query string) int {
	source := s.MenuSource
	if s.ModName != "" {
		source = "mod"
	}
	return menuMatch(query, 1, s.Name, s.Description, source, s.Path)
}

// A partially visible ending can still be accepted in full. Clip at a
// grapheme boundary so a narrow terminal cannot split a displayed character.
func (p *inlineSkills) visibleSuffix(width int) string {
	if p == nil {
		return ""
	}
	p.suffixVisible = false
	if p.dismissed || p.suffix == "" || width <= 0 {
		return ""
	}
	clusters := uniseg.NewGraphemes(p.suffix)
	end := 0
	for clusters.Next() {
		width -= clusters.Width()
		if width < 0 {
			break
		}
		_, end = clusters.Positions()
	}
	p.suffixVisible = end > 0
	return p.suffix[:end]
}

func (c *composer) inlineKey(k key) bool {
	p := c.inline
	if p == nil || p.dismissed {
		return false
	}
	if p.anyMatches && (k == '\t' || k == backTab) {
		step := 1
		if k == backTab {
			step = -1
		}
		next := nextSkillSource(p.source, step, func(source string) bool {
			return slices.ContainsFunc(p.catalog, func(s workspace.Skill) bool { return skillSource(s) == source })
		})
		if next != p.source {
			p.source, p.selected = next, 0
			p.filter(string(c.text[p.start+1 : c.skillQueryEnd(p.start)]))
		}
		return true
	}
	if len(p.matches) == 0 {
		if k == 27 && p.anyMatches {
			p.dismissed = true
			return true
		}
		return false
	}
	switch k {
	case up, down, selectUp, selectDown, pageUp, pageDown, selectPageUp, selectPageDown:
		delta := verticalDelta(k, c.pageRows)
		p.selected = max(0, min(len(p.matches)-1, p.selected+delta))
	case 27:
		p.dismissed = true
	case right, '\r', '\n':
		if k == right && !p.suffixVisible {
			return false
		}
		s := p.matches[p.selected]
		if k == right {
			s = *p.completion
		}
		end := len(c.text)
		if p.pasted {
			end = c.skillQueryEnd(p.start)
		}
		ownsSpace := end == len(c.text) || c.text[end] >= 0xc0
		label := []rune("$" + s.Name)
		if ownsSpace {
			label = append(label, ' ')
		}
		if !c.replaceWithPastes(p.start, end, label, p.start+len(label), nil) {
			c.inline = nil
			return true
		}
		c.edits = editHistory{}
		c.autoSpaceCursor = 0
		if ownsSpace {
			c.autoSpaceCursor = c.cursor
		}
		c.bound = append(c.bound, boundSkill{start: p.start, skill: s, ownsSpace: ownsSpace})
		slices.SortStableFunc(c.bound, func(a, b boundSkill) int { return cmp.Compare(a.start, b.start) })
		c.inline = nil
	default:
		return false
	}
	return true
}
