package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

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
	switch name {
	case "ctrl+c":
		return "", errors.New("ctrl+c is reserved for gx: interrupts a running turn and exits")
	case "ctrl+d", "ctrl+g", "ctrl+o", "ctrl+p", "ctrl+t", "ctrl+x", "ctrl+enter", "alt+enter":
		return "", fmt.Errorf("%s is reserved for gx", name)
	}
	return name, nil
}

func ValidateShortcut(value any) error {
	switch v := value.(type) {
	case string:
		name, _, hasArgs := strings.Cut(v, " ")
		if len(v) > 1024 || strings.HasSuffix(v, " ") || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return errors.New("invalid shortcut command")
		}
		switch name {
		case "/help", "/status", "/stats", "/usage", "/version", "/credits", "/balance":
			if !hasArgs {
				return nil
			}
		case "/model", "/fast", "/effort", "/statusline", "/sound", "/ultrafast":
			return nil
		}
		return fmt.Errorf("%q is not available from shortcuts", v)
	case map[string]any:
		provider, _ := v["provider"].(string)
		id, _ := v["model"].(string)
		effort, _ := v["effort"].(string)
		_, fast := v["fast_mode"].(bool)
		if len(v) != 4 || !slices.Contains([]string{"chat", "responses", "gateway", "codex", "google", "grok"}, provider) || !fast || len(id) == 0 || len(id) > 1024 || strings.TrimSpace(id) != id || strings.IndexFunc(id, unicode.IsControl) >= 0 {
			return errors.New("invalid shortcut model preset")
		}
		_, err := model.ParseEffort(effort)
		return err
	default:
		return errors.New("expected a slash command or model preset")
	}
}

func shortcutMap(obj map[string]any) (map[string]any, error) {
	value, found := obj["shortcuts"]
	if !found {
		return nil, nil
	}
	m, ok := value.(map[string]any)
	if !ok || len(m) > 32 {
		return nil, errors.New("shortcuts must be an object of at most 32 bindings")
	}
	out := make(map[string]any, len(m))
	for _, raw := range slices.Sorted(maps.Keys(m)) {
		name, err := ShortcutChord(raw)
		if err == nil {
			err = ValidateShortcut(m[raw])
		}
		if err != nil {
			return nil, fmt.Errorf("profile shortcut %q is invalid: %w", raw, err)
		}
		if _, ok := out[name]; ok {
			return nil, fmt.Errorf("duplicate shortcut %q", name)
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
