package terminal

import (
	"fmt"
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
	catalog       []workspace.Skill
	matches       []workspace.Skill
	selected      int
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
	for i := c.cursor - 1; i >= 0 && !unicode.IsSpace(c.text[i]); i-- {
		if c.text[i] == '$' && start < 0 {
			if i > 0 && c.text[i-1] == '\\' {
				return -1
			}
			start = i
		}
	}
	if start >= 0 && workspace.InsideFileMention(string(c.text), len(string(c.text[:start]))) {
		return -1
	}
	return start
}

func (c *composer) updateInline(w *workspace.Workspace) {
	start := c.inlineStart()
	if start < 0 {
		c.inline = nil
		return
	}
	if c.inline == nil || c.inline.start != start {
		c.inline = &inlineSkills{start: start, catalog: w.SkillCatalog()}
	}
	p := c.inline
	if p.dismissed {
		return
	}
	typed := string(c.text[start+1:])
	query := strings.ToLower(typed)
	p.completion, p.suffix, p.suffixVisible = nil, "", false
	p.matches = p.matches[:0]
	p.selected = 0
	var buckets [12][]workspace.Skill
	for i, s := range p.catalog {
		if p.completion == nil && typed != "" && len(s.Name) > len(typed) && strings.EqualFold(s.Name[:len(typed)], typed) {
			p.completion = &p.catalog[i]
			p.suffix = s.Name[len(typed):]
		}
		score := skillScore(s, query)
		if score > 0 {
			buckets[score] = append(buckets[score], s)
		}
	}
	for i := len(buckets) - 1; i > 0; i-- {
		p.matches = append(p.matches, buckets[i]...)
	}
}

func skillScore(s workspace.Skill, query string) int {
	name := strings.ToLower(s.Name)
	switch {
	case name == query:
		return 11
	case strings.HasPrefix(name, query):
		return 10
	case strings.Contains(name, query):
		return 8
	case strings.Contains(strings.ToLower(s.Description), query), strings.Contains(strings.ToLower(s.Path), query), strings.Contains(strings.ToLower(s.MenuSource), query):
		return 6
	}
	// Keep trailing prose punctuation from acting as a fuzzy name match.
	for _, r := range query {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return 0
		}
	}
	return min(4, modelMatch(name, query))
}

func (p *inlineSkills) hint(width int) string {
	if p == nil || p.dismissed || len(p.matches) == 0 || width <= 0 {
		return ""
	}
	s := p.matches[p.selected]
	label := fmt.Sprintf("  [%d/%d] %s · %s", p.selected+1, len(p.matches), s.Name, s.Path)
	// Do not expose control bytes from a display path in the raw terminal.
	label = clean(label)
	label = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, label)
	var row composer
	row.set(label)
	row.cursor = 0
	text, _ := row.viewport(width)
	return text
}

// A partially visible ending can still be accepted in full. Clip at a
// grapheme boundary so a narrow terminal cannot split a displayed character.
func (p *inlineSkills) visibleSuffix(width int) string {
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
	if p == nil || p.dismissed || len(p.matches) == 0 {
		return false
	}
	switch k {
	case up:
		p.selected = max(0, p.selected-1)
	case down:
		p.selected = min(len(p.matches)-1, p.selected+1)
	case 27:
		p.dismissed = true
	case right, '\t', '\r', '\n':
		if k == right && !p.suffixVisible {
			return false
		}
		s := p.matches[p.selected]
		if (k == right || k == '\t') && p.suffixVisible {
			s = *p.completion
		}
		label := []rune("$" + s.Name + " ")
		if !c.replaceWithPastes(p.start, len(c.text), label, p.start+len(label), nil) {
			return true
		}
		c.edits = editHistory{}
		c.autoSpaceCursor = c.cursor
		c.bound = append(c.bound, boundSkill{start: p.start, skill: s, ownsSpace: true})
		c.inline = nil
	default:
		return false
	}
	return true
}
