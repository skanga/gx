package terminal

import (
	"fmt"
	"path/filepath"
	"strings"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/syntax"
)

// userMessageFill follows the theme when the terminal does not report its RGB.
func (t *Terminal) userMessageFill() string {
	if !t.messageBackground || !t.colorEnabled() || strings.EqualFold(t.currentTheme(), "off") {
		return ""
	}
	light := t.currentPalette(true).Light
	bg := t.terminalBG
	fill, foreground := "\x1b[48;5;236m", "\x1b[38;5;255m"
	target, percent := 255, 8
	if light {
		fill, foreground = "\x1b[48;5;255m", "\x1b[38;5;235m"
		target, percent = 0, 5
	}
	if bg == nil {
		return fill + foreground
	}
	if !profile.TerminalTruecolor() {
		return fill
	}
	tint := func(value int) int { return (value*(100-percent) + target*percent) / 100 }
	return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", tint(bg.rgb[0]), tint(bg.rgb[1]), tint(bg.rgb[2]))
}

func (t *Terminal) userMessageMarker() string {
	if !t.raw {
		return ""
	}
	if !t.colorEnabled() {
		return "┃"
	}
	return t.currentPalette(true).Paint("user_card_marker", "┃")
}

func userMessageRows(text, marker, fill string, width int) []string {
	var rows []string
	textWidth := width - 2
	if fill != "" && width >= 4 {
		textWidth--
	} else {
		fill = ""
	}
	for _, line := range strings.Split(text, "\n") {
		wordWrap := blockWriter{width: max(1, textWidth)}
		wordWrap.writeWords(line)
		for _, part := range strings.Split(wordWrap.out.String(), "\n") {
			if width < 3 {
				rows = append(rows, part)
				continue
			}
			padding := 0
			if fill != "" {
				padding = max(0, textWidth-blockWidth(part))
			}
			rows = append(rows, marker+fill+" \x1b[1m"+part+strings.Repeat(" ", padding)+"\x1b[0m")
		}
	}
	return rows
}

// Keep attachment bytes out of scrollback layout closures.
type imageLabel struct{ marker, label, path string }

func imageLabels(images []model.Image) []imageLabel {
	var labels []imageLabel
	for _, im := range images {
		if im.ID <= 0 {
			continue
		}
		path := imagePathForLink(im)
		labels = append(labels, imageLabel{im.Placeholder(), fmt.Sprintf("[Image %d]", im.ID), path})
	}
	return labels
}

func imagePathForLink(im model.Image) string {
	if im.LocalPath != "" {
		return im.LocalPath
	}
	return im.Name
}

func (l imageLabel) render() string {
	if filepath.IsAbs(l.path) && !strings.ContainsAny(l.path, "\\…") {
		switch strings.ToLower(filepath.Ext(l.path)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp":
			return localFileLink(l.label, l.path)
		}
	}
	return l.label
}

// Render only validated bindings. Byte offsets refer to the original, unsanitized
// prompt; clean each literal segment before adding terminal styles.
func userPromptText(text string, spans []model.SkillSpan, labels []imageLabel, palette syntax.Palette, fill string) string {
	literal := func(raw string) string {
		if len(labels) == 0 {
			return clean(raw)
		}
		var out strings.Builder
		start := 0
		for _, match := range literalImageMarker.FindAllStringIndex(raw, -1) {
			for _, l := range labels {
				if raw[match[0]:match[1]] == l.marker {
					out.WriteString(clean(raw[start:match[0]]))
					out.WriteString(l.render())
					start = match[1]
					break
				}
			}
		}
		out.WriteString(clean(raw[start:]))
		return out.String()
	}
	if len(spans) == 0 {
		return literal(text)
	}
	var b strings.Builder
	at := 0
	for _, span := range spans {
		if span.Start < at || !span.Matches(text) {
			continue
		}
		b.WriteString(literal(text[at:span.Start]))
		b.WriteString(palette.Paint("user_card_accent", clean(span.Name)))
		b.WriteString(fill)
		b.WriteString("\x1b[1m")
		at = span.Start + len(span.Name) + 1
	}
	b.WriteString(literal(text[at:]))
	return b.String()
}

// Retain the unstyled prompt for theme changes, preference changes and resizes.
func (t *Terminal) printUserMessage(prefix, text string, spans []model.SkillSpan, images ...model.Image) {
	labels := imageLabels(images)
	plain := clean(prefix) + clean(text) + "\n"
	if t.resumeWrites != nil {
		t.resumeWrites.submitted(plain)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	render := func(width int) string {
		fill := t.userMessageFill()
		marker := t.userMessageMarker()
		if marker == "" {
			return plain
		}
		if width <= 0 {
			width = 80
		}
		return strings.Join(userMessageRows(userPromptText(text, spans, labels, t.currentPalette(t.colorEnabled()), fill), marker, fill, width), "\n") + "\n"
	}
	t.printWithLayoutLocked(render(t.display.width), render)
}
