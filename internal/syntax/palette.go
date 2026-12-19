package syntax

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
)

type Palette struct {
	Light                                                           bool
	disabled                                                        bool
	keyword, literal, number, comment, function, variable, operator string
	constant, typeName, punctuation, call, added, removed           string
	closing                                                         map[string]string
	styles                                                          map[string]string
}

func Builtin(light bool) Palette {
	keyword, literal, comment := "\x1b[38;5;252m", "\x1b[38;5;250m", "\x1b[38;5;245m"
	hint, status := "\x1b[38;5;255m", "\x1b[38;5;245m"
	dim := "\x1b[38;5;245m"
	selected := "\x1b[1;38;5;255m"
	fill := "\x1b[48;5;239m\x1b[38;5;255m"
	if light {
		dim = "\x1b[38;5;247m"
		selected = "\x1b[1;38;5;235m"
		fill = "\x1b[48;5;251m\x1b[38;5;237m"
		hint, status = "\x1b[38;5;235m", "\x1b[38;5;241m"
		keyword, literal, comment = "\x1b[38;5;238m", "\x1b[38;5;241m", "\x1b[38;5;243m"
	}
	return Palette{
		styles: map[string]string{
			"approval_button_inactive": fill,
			"diff_added":               keyword,
			"diff_removed":             keyword,
			"user_card_accent":         keyword,
			"user_card_marker":         hint,
			"tag":                      selected,
			"dim":                      dim,
			"selected_completion":      selected,
			"hint":                     hint,
			"statusline":               status,
			"tool_stdout":              "\x1b[38;5;245m",
			"tool_stderr":              "\x1b[38;5;252m",
		},
		closing: map[string]string{fill: reset + "\x1b[49m", selected: reset + "\x1b[22m"},
		Light:   light, keyword: keyword, literal: literal,
		number: literal, comment: comment, function: keyword,
		variable: keyword, operator: keyword, constant: literal,
		added: "\x1b[38;5;71m", removed: "\x1b[38;5;167m",
	}
}

// Off uses the terminal's own ANSI colors.
func Off() Palette {
	return Palette{
		styles: map[string]string{
			"approval_button_inactive": "\x1b[7m", "diff_added": "\x1b[32m",
			"diff_removed":        "\x1b[31m",
			"diff_added_word":     "\x1b[1;32m",
			"diff_removed_word":   "\x1b[1;31m",
			"user_card_accent":    "\x1b[36m",
			"user_card_marker":    "\x1b[39m",
			"tag":                 "\x1b[1;39m",
			"dim":                 "\x1b[90m",
			"selected_completion": "\x1b[1;39m",
			"hint":                "\x1b[39m",
			"statusline":          "\x1b[90m",
			"tool_stdout":         "\x1b[90m",
			"tool_stderr":         "\x1b[31m",
		},
		closing: map[string]string{"\x1b[7m": "\x1b[27m", "\x1b[1;32m": reset + "\x1b[22m", "\x1b[1;31m": reset + "\x1b[22m", "\x1b[1;39m": reset + "\x1b[22m"},
		keyword: "\x1b[35m", literal: "\x1b[32m", number: "\x1b[33m",
		constant: "\x1b[33m", comment: "\x1b[90m", function: "\x1b[34m",
		call: "\x1b[34m", variable: reset, operator: reset,
		punctuation: reset, typeName: "\x1b[36m", added: "\x1b[32m",
		removed: "\x1b[31m",
	}
}

func (p Palette) closeStyle(open string) string {
	if close := p.closing[open]; close != "" {
		return close
	}
	return reset
}

// Style returns the theme's overrides for a rendered element.
func (p Palette) Style(slot, open, close string) (string, string) {
	themed := p.styles[slot]
	switch slot {
	case "diff_added_marker":
		themed = p.added
	case "diff_removed_marker":
		themed = p.removed
	}
	if themed != "" {
		return themed, p.closeStyle(themed)
	}
	return open, close
}

func (p Palette) Paint(slot, text string) string {
	if text == "" {
		return ""
	}
	open, close := p.Style(slot, "", "")
	return open + text + close
}

// AgentStyle matches fx's stable name mapping. Missing slots do not
// participate, and a theme without agent colors leaves names unstyled.
func (p Palette) AgentStyle(name string) (string, string) {
	if name == "" {
		return "", ""
	}
	var colors [6]string
	n := 0
	for _, slot := range [...]string{"agent_1", "agent_2", "agent_3", "agent_4", "agent_5", "agent_6"} {
		if open := p.styles[slot]; open != "" {
			colors[n] = open
			n++
		}
	}
	if n == 0 {
		return "", ""
	}
	h := fnv.New32a()
	h.Write([]byte(name))
	open := colors[h.Sum32()%uint32(n)]
	return open, p.closeStyle(open)
}

func ansi256(rgb []byte) int {
	levels := [...]int{0, 95, 135, 175, 215, 255}
	cube, distance := 16, 0
	for i, multiplier := range [...]int{36, 6, 1} {
		best, err := 0, 256*256
		for j, level := range levels {
			d := int(rgb[i]) - level
			if d*d < err {
				best, err = j, d*d
			}
		}
		cube += best * multiplier
		distance += err
	}
	avg := (int(rgb[0]) + int(rgb[1]) + int(rgb[2])) / 3
	gray := min(23, max(0, (avg-8)/10))
	grayDistance := 0
	for _, v := range rgb {
		d := int(v) - (8 + 10*gray)
		grayDistance += d * d
	}
	if grayDistance < distance {
		return 232 + gray
	}
	return cube
}

func parseHex(value string) ([]byte, bool) {
	hexColor, ok := strings.CutPrefix(value, "#")
	if !ok {
		return nil, false
	}
	if len(hexColor) == 3 {
		hexColor = strings.Repeat(hexColor[:1], 2) + strings.Repeat(hexColor[1:2], 2) + strings.Repeat(hexColor[2:], 2)
	}
	rgb, err := hex.DecodeString(hexColor)
	if err != nil || !(len(rgb) == 3 || len(rgb) == 4) {
		return nil, false
	}
	return rgb, true
}

func colorParam(prefix, value string, truecolor bool) (string, bool) {
	rgb, ok := parseHex(value)
	if !ok || len(rgb) == 4 && rgb[3] != 255 {
		return "", false
	}
	if truecolor {
		return fmt.Sprintf("%s;2;%d;%d;%d", prefix, rgb[0], rgb[1], rgb[2]), true
	}
	return fmt.Sprintf("%s;5;%d", prefix, ansi256(rgb[:3])), true
}

func parseStyle(value any, truecolor bool) (string, string, bool) {
	fields, ok := value.(map[string]any)
	if fg, plain := value.(string); plain {
		fields = map[string]any{"fg": fg}
	} else if !ok {
		return "", "", false
	}
	var params []string
	close := reset
	attrs := ""
	for _, attr := range []struct{ name, param, close string }{{"bold", "1", "\x1b[22m"}, {"italic", "3", "\x1b[23m"}} {
		if v, has := fields[attr.name]; has {
			on, valid := v.(bool)
			if !valid {
				return "", "", false
			}
			if on {
				params = append(params, attr.param)
				attrs += attr.close
			}
		}
	}
	hasColor := false
	for _, field := range []struct{ name, prefix string }{{"fg", "38"}, {"bg", "48"}} {
		if v, has := fields[field.name]; has {
			color, _ := v.(string)
			param, valid := colorParam(field.prefix, color, truecolor)
			if !valid {
				return "", "", false
			}
			params = append(params, param)
			hasColor = true
			if field.name == "bg" {
				close += "\x1b[49m"
			}
		}
	}
	return "\x1b[" + strings.Join(params, ";") + "m", close + attrs, hasColor
}

// ParsePalette resolves a profile theme's code-fence styles.
func ParsePalette(data []byte, truecolor bool) (Palette, bool) {
	var root map[string]any
	if json.Unmarshal(data, &root) != nil || root == nil {
		return Palette{}, false
	}
	if isEditorTheme(root) {
		var ok bool
		root, ok = editorPaletteSlots(root)
		if !ok {
			return Palette{}, false
		}
	}
	light := false
	if v, ok := root["type"]; ok {
		name, _ := v.(string)
		light = strings.EqualFold(name, "light")
		if !light && !strings.EqualFold(name, "dark") {
			return Palette{}, false
		}
	}
	if v, ok := root["name"]; ok {
		if name, _ := v.(string); name == "" {
			return Palette{}, false
		}
	}
	p := Builtin(light)

	if truecolor {
		p.added = "\x1b[38;2;48;164;108m"
		p.removed = "\x1b[38;2;229;72;77m"
	}
	if v, has := root["colors"]; has {
		colors, ok := v.(map[string]any)
		if !ok {
			return Palette{}, false
		}
		for key, spec := range colors {
			open, close, ok := parseStyle(spec, truecolor)
			if !ok {
				return Palette{}, false
			}
			switch key {
			case "divider", "permission_auto", "system_notice_label",
				"agent_1", "agent_2", "agent_3", "agent_4", "agent_5", "agent_6",
				"approval_button_inactive", "diff_added", "diff_removed", "diff_added_word", "diff_removed_word", "user_card_accent", "user_card_marker", "dim", "tag", "selected_completion", "hint", "statusline", "tool_stdout", "tool_stderr", "inline_code", "link", "heading", "quote", "list_marker", "task_completed", "rule":
				p.styles[key] = open
				p.closing[open] = close
			case "foreground", "diff_added_marker", "diff_removed_marker":
				if close != reset {
					return Palette{}, false
				}
				if key == "diff_added_marker" {
					p.added = open
				}
				if key == "diff_removed_marker" {
					p.removed = open
				}
			}
		}
	}
	slots := map[string]*string{
		"keyword": &p.keyword, "string": &p.literal, "number": &p.number,
		"constant": &p.constant, "function": &p.function, "variable": &p.variable,
		"operator": &p.operator, "type": &p.typeName, "punctuation": &p.punctuation,
		"comment": &p.comment,
	}
	if v, has := root["syntax"]; has {
		switch value := v.(type) {
		case bool:
			p.disabled = !value
		case map[string]any:
			for name, spec := range value {
				open, close, ok := parseStyle(spec, truecolor)
				if !ok {
					return Palette{}, false
				}
				if slot := slots[name]; slot != nil {
					*slot = open
					p.closing[open] = close
				}
			}
			if _, explicit := value["constant"]; !explicit {
				p.constant = p.number
			}
			if _, set := value["function"]; set {
				p.call = p.function
			}
		default:
			return Palette{}, false
		}
	}
	return p, true
}
