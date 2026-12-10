package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/model"
)

// ShortcutChord normalizes a profile binding without letting it capture ordinary typing.
func ShortcutChord(raw string) (string, error) {
	invalid := errors.New("use a key chord such as ctrl+2, alt+m, or f8")
	if len(raw) > 64 || strings.IndexFunc(raw, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", invalid
	}
	parts := strings.Split(strings.ToLower(raw), "+")
	k := parts[len(parts)-1]
	mods := parts[:len(parts)-1]
	if strings.HasSuffix(raw, "++") {
		k = "+"
		mods = mods[:len(mods)-1]
	}
	text := len(k) == 1 || slices.Contains([]string{"enter", "tab", "backspace", "space"}, k)
	if !text && !slices.Contains(strings.Fields("left right up down home end page_up page_down delete f1 f2 f3 f4 f5 f6 f7 f8 f9 f10 f11 f12"), k) {
		return "", invalid
	}
	var order []string
	for _, m := range []string{"ctrl", "alt", "shift", "super"} {
		if slices.Contains(mods, m) {
			order = append(order, m)
		}
	}
	if len(order) != len(mods) || text && (len(order) == 0 || len(order) == 1 && order[0] == "shift") {
		return "", invalid
	}
	name := strings.Join(append(order, k), "+")
	if reason := reservedShortcut[name]; reason != "" {
		return "", fmt.Errorf("%s is reserved for gx: %s", name, reason)
	}
	return name, nil
}

var reservedShortcut = map[string]string{
	"ctrl+c":     "interrupts a running turn and exits",
	"ctrl+d":     "exits gx",
	"ctrl+g":     "restarts for an update, or cancels the waiting restart",
	"ctrl+o":     "opens the full transcript",
	"ctrl+p":     "opens the model catalog",
	"ctrl+t":     "cycles the reasoning effort",
	"ctrl+x":     "opens the agent list",
	"ctrl+enter": "submits the prompt",
	"alt+enter":  "inserts a newline",
}

type ShortcutRoute int

const (
	ShortcutRefused ShortcutRoute = iota
	ShortcutRun
	ShortcutCatalog
	ShortcutPreview
)

// ShortcutCommandRoute is shared by profile validation and keyboard dispatch.
func ShortcutCommandRoute(text string) ShortcutRoute {
	head, rest, hasArgs := strings.Cut(text, " ")
	switch head {
	case "/help", "/status", "/stats", "/usage", "/version":
		if !hasArgs {
			return ShortcutRun
		}
	case "/credits", "/balance":
		if !hasArgs {
			return ShortcutPreview
		}
	case "/sound", "/statusline":
		return ShortcutPreview
	case "/fast":
		return ShortcutRun
	case "/effort":
		if hasArgs {
			return ShortcutRun
		}
		return ShortcutPreview
	case "/model":
		if hasArgs {
			return ShortcutPreview
		}
		return ShortcutCatalog
	case "/ultrafast":
		switch strings.ToLower(strings.TrimSpace(rest)) {
		case "", "on", "off", "status":
			return ShortcutRun
		default:
			return ShortcutPreview
		}
	}
	return ShortcutRefused
}

func shortcutTextSafe(text string) bool {
	return utf8.ValidString(text) && strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || r >= 0x200b && r <= 0x200f || r >= 0x2028 && r <= 0x202e || r >= 0x2060 && r <= 0x206f || r == 0xfeff
	}) < 0
}

func validateShortcut(value any) (field, reason string, err error) {
	switch v := value.(type) {
	case string:
		head, _, _ := strings.Cut(v, " ")
		if len(v) > 1024 || len(head) < 2 || head[0] != '/' || head[1] < 'a' || head[1] > 'z' ||
			strings.Trim(head[1:], "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || strings.HasSuffix(v, " ") || !shortcutTextSafe(v) {
			return "", "", errors.New("invalid shortcut command")
		}
		if ShortcutCommandRoute(v) == ShortcutRefused {
			reason := v + " is not available from shortcuts"
			if len(reason) > 256 {
				reason = "this command is not available from shortcuts"
			}
			return "", reason, errors.New(reason)
		}
	case map[string]any:
		required := []string{"provider", "model", "effort", "fast_mode"}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if !slices.Contains(required, key) {
				return key, "", errors.New("unknown shortcut model preset field")
			}
		}
		provider, _ := v["provider"].(string)
		if !slices.Contains([]string{"chat", "responses", "gateway", "codex", "google", "grok"}, provider) {
			return "provider", "", errors.New("invalid shortcut provider")
		}
		id, _ := v["model"].(string)
		if !model.ValidModelID(id) || !shortcutTextSafe(id) {
			return "model", "", errors.New("invalid shortcut model")
		}
		effort, _ := v["effort"].(string)
		if _, err := model.ParseEffort(effort); err != nil {
			return "effort", "", err
		}
		if _, ok := v["fast_mode"].(bool); !ok {
			return "fast_mode", "", errors.New("invalid shortcut fast mode")
		}
	default:
		return "", "", errors.New("expected a slash command or model preset")
	}
	return "", "", nil
}

func ValidateShortcut(value any) error {
	_, _, err := validateShortcut(value)
	return err
}

type ShortcutProblem struct{ key, reason string }

func (p *ShortcutProblem) Error() string {
	key := p.key
	if !shortcutTextSafe(key) {
		key = strconv.QuoteToASCII(key)
	}
	msg := "invalid_shortcuts; key=" + key
	if p.reason != "" {
		msg += "; " + p.reason
	}
	return msg + "; the shortcuts map is ignored; other settings still load; bind each key to a command or a model preset (see gx config schema); at most 32 shortcuts"
}

func shortcutMap(obj map[string]any) (map[string]any, error) {
	value, found := obj["shortcuts"]
	if !found {
		return nil, nil
	}
	m, ok := value.(map[string]any)
	if !ok || len(m) > 32 {
		return nil, &ShortcutProblem{key: "shortcuts"}
	}
	out := make(map[string]any, len(m))
	for _, raw := range slices.Sorted(maps.Keys(m)) {
		key := "shortcuts." + raw
		name, err := ShortcutChord(raw)
		if err != nil {
			reason := ""
			if strings.Contains(err.Error(), " is reserved for gx:") {
				reason = err.Error()
			}
			return nil, &ShortcutProblem{key, reason}
		}
		if _, ok := out[name]; ok {
			return nil, &ShortcutProblem{key: key}
		}
		field, reason, err := validateShortcut(m[raw])
		if err != nil {
			if field != "" {
				key += "." + field
			}
			return nil, &ShortcutProblem{key, reason}
		}
		out[name] = m[raw]
	}
	return out, nil
}

func Shortcuts(root string) (map[string]any, error) {
	raw, err := SettingsJSON(root)
	if err != nil || raw == nil {
		return nil, err
	}
	var obj map[string]any
	if err = json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	return shortcutMap(obj)
}

func SetShortcut(root, chord string, value any) (bool, error) {
	name, err := ShortcutChord(chord)
	if err != nil {
		return false, err
	}
	return editSettings(root, nil, true, func(obj map[string]any) (bool, error) {
		m, ok := obj["shortcuts"].(map[string]any)
		if !ok {
			if _, exists := obj["shortcuts"]; exists {
				return false, errors.New("shortcuts must be an object")
			}
			if value == nil {
				return false, nil
			}
			m = map[string]any{}
			obj["shortcuts"] = m
		}
		found := false
		for old := range m {
			if key, err := ShortcutChord(old); err == nil && key == name {
				if value != nil {
					return false, fmt.Errorf("%s already has a shortcut; unset it first", name)
				}
				delete(m, old)
				found = true
			}
		}
		if value != nil {
			m[name] = value
		} else if !found {
			return false, nil
		}
		if len(m) == 0 {
			delete(obj, "shortcuts")
		}
		_, err := shortcutMap(obj)
		return err == nil, err
	})
}
