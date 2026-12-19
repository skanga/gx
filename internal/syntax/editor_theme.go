package syntax

import (
	"fmt"
	"strings"
)

// A tokenColors array or a dotted workbench color key selects the VS Code schema.
func isEditorTheme(root map[string]any) bool {
	if _, ok := root["tokenColors"].([]any); ok {
		return true
	}
	colors, _ := root["colors"].(map[string]any)
	for key := range colors {
		if strings.Contains(key, ".") {
			return true
		}
	}
	return false
}

type rgb [3]byte

func (c rgb) hex() string { return fmt.Sprintf("#%02x%02x%02x", c[0], c[1], c[2]) }

func editorColor(value any, background rgb) (rgb, bool) {
	s, _ := value.(string)
	raw, ok := parseHex(s)
	if !ok {
		return rgb{}, false
	}
	color := rgb(raw[:3])
	if len(raw) == 4 {
		alpha := int(raw[3])
		for i := range color {
			color[i] = byte((int(color[i])*alpha + int(background[i])*(255-alpha) + 127) / 255)
		}
	}
	return color, true
}

func scopeScore(selectors, target string) int {
	score := 0
	for _, part := range strings.Split(selectors, ",") {
		scope := strings.Trim(part, " \t")
		if strings.Contains(scope, " ") {
			continue
		}
		if scope == target {
			return 2
		}
		if strings.HasPrefix(scope, target+".") {
			score = 1
		}
	}
	return score
}

// Use the same slot renderer for native and VS Code files, including ANSI-256
// quantization and the inherited number/constant and function/call colors.
func editorPaletteSlots(root map[string]any) (map[string]any, bool) {
	colors, _ := root["colors"].(map[string]any)
	bg, declared := editorColor(colors["editor.background"], rgb{})
	light := (299*int(bg[0])+587*int(bg[1])+114*int(bg[2]))/1000 >= 128
	if value, ok := root["type"]; ok {
		name, _ := value.(string)
		switch strings.ToLower(name) {
		case "light", "hc-light":
			light = true
		case "dark", "hc":
			light = false
		default:
			return nil, false
		}
	}
	variant := "dark"
	if light {
		variant = "light"
		if !declared {
			bg = rgb{255, 255, 255}
		}
	}
	workbench := map[string]any{}
	selection := map[string]any{}
	for _, key := range []string{"editor.foreground", "foreground"} {
		if c, ok := editorColor(colors[key], bg); ok {
			selection["fg"] = c.hex()
			break
		}
	}
	if c, ok := editorColor(colors["editor.lineHighlightBackground"], bg); ok {
		selection["bg"] = c.hex()
	}
	if len(selection) > 0 {
		workbench["approval_button_inactive"] = selection
	}
	for _, slot := range []struct {
		name    string
		sources []string
	}{
		{"diff_added_word", []string{"diffEditor.insertedTextBackground", "diffEditor.insertedLineBackground"}},
		{"diff_removed_word", []string{"diffEditor.removedTextBackground", "diffEditor.removedLineBackground"}},
		{"diff_added_marker", []string{"editorGutter.addedBackground", "terminal.ansiGreen"}},
		{"diff_removed_marker", []string{"editorGutter.deletedBackground", "terminal.ansiRed"}},
		{"link", []string{"textLink.foreground"}},
		{"inline_code", []string{"terminal.ansiCyan", "editor.foreground", "foreground"}},
		{"tag", []string{"editor.foreground", "foreground"}},
		{"dim", []string{"editorLineNumber.foreground", "editor.foreground", "foreground"}},
		{"selected_completion", []string{"editor.foreground", "foreground"}},
		{"user_card_accent", []string{"editor.foreground", "foreground"}},
		{"user_card_marker", []string{"editor.foreground", "foreground"}},
		{"hint", []string{"editor.foreground", "foreground"}},
		{"statusline", []string{"statusBar.foreground", "editor.foreground", "foreground"}},
		{"tool_stdout", []string{"terminal.foreground", "editor.foreground", "foreground"}},
		{"tool_stderr", []string{"editorWarning.foreground", "terminal.foreground", "editor.foreground"}},
		{"task_completed", []string{"terminal.ansiGreen", "editor.foreground", "foreground"}},
	} {
		for _, key := range slot.sources {
			if c, ok := editorColor(colors[key], bg); ok {
				if slot.name == "diff_added_word" || slot.name == "diff_removed_word" {
					workbench[slot.name] = map[string]any{"bg": c.hex()}
				} else if slot.name == "selected_completion" || slot.name == "tag" {
					workbench[slot.name] = map[string]any{"fg": c.hex(), "bold": true}
				} else {
					workbench[slot.name] = c.hex()
				}
				break
			}
		}
	}
	syntax := map[string]any{}
	scores := map[string]int{}
	entries, _ := root["tokenColors"].([]any)
	for _, value := range entries {
		entry, _ := value.(map[string]any)
		settings, _ := entry["settings"].(map[string]any)
		fg, ok := editorColor(settings["foreground"], bg)
		if !ok {
			continue
		}
		scopes, _ := entry["scope"].([]any)
		if s, ok := entry["scope"].(string); ok {
			scopes = []any{s}
		}
		font, _ := settings["fontStyle"].(string)
		for _, target := range editorScopes {
			score := 0
			for _, v := range scopes {
				if s, ok := v.(string); ok {
					score = max(score, scopeScore(s, target.scope))
				}
			}
			if score == 0 || score < scores[target.slot] {
				continue
			}
			scores[target.slot] = score
			slots := syntax
			switch target.slot {
			case "heading", "list_marker", "quote":
				slots = workbench
			}
			slots[target.slot] = map[string]any{"fg": fg.hex(), "bold": strings.Contains(font, "bold"), "italic": strings.Contains(font, "italic")}
		}
	}
	return map[string]any{"type": variant, "colors": workbench, "syntax": syntax}, true
}

var editorScopes = [...]struct{ slot, scope string }{
	{"keyword", "keyword"}, {"string", "string"}, {"number", "constant.numeric"}, {"comment", "comment"},
	{"function", "entity.name.function"}, {"variable", "variable"}, {"operator", "keyword.operator"},
	{"heading", "markup.heading"}, {"list_marker", "punctuation.definition.list"}, {"quote", "markup.quote"},
	{"constant", "constant.language"}, {"type", "entity.name.type"}, {"punctuation", "punctuation"},
}
