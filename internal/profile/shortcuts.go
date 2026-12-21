package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/model"
)

var (
	ErrInvalidChord     = errors.New("use a key chord such as ctrl+2, alt+m, or f8")
	ErrShortcutOccupied = errors.New("that key already has a shortcut; unset it first")
	ErrShortcutRefused  = errors.New("this command is not available from shortcuts; type it yourself if you intend to run it")
)

// ShortcutChord normalizes a profile binding without letting it capture ordinary typing.
func ShortcutChord(raw string) (string, error) {
	invalid := ErrInvalidChord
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
			return "", reason, ErrShortcutRefused
		}
	case map[string]any:
		required := []string{"provider", "model", "effort", "fast_mode"}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if !slices.Contains(required, key) {
				return key, "", errors.New("unknown shortcut model preset field")
			}
		}
		provider, _ := v["provider"].(string)
		if len(provider) != utf8.RuneCountInString(provider) || !slices.Contains([]string{"chat", "responses", "gateway", "codex", "google", "grok", "copilot", "anthropic"}, strings.ToLower(provider)) {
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

type ShortcutProblem struct{ key, reason, chord string }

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

// shortcutMap reads keys in file order so diagnostics point to the first
// rejected binding, including when two spellings normalize to one chord.
func shortcutMap(raw json.RawMessage) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if tok, _ := d.Token(); tok != json.Delim('{') {
		return nil, &ShortcutProblem{key: "shortcuts"}
	}
	type binding struct {
		chord  string
		action any
	}
	var bindings []binding
	for d.More() {
		if len(bindings) == 32 {
			return nil, &ShortcutProblem{key: "shortcuts"}
		}
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok {
			return nil, &ShortcutProblem{key: "shortcuts"}
		}
		var value any
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		bindings = append(bindings, binding{name, value})
	}
	out := make(map[string]any, len(bindings))
	for _, entry := range bindings {
		raw := entry.chord
		key := "shortcuts." + raw
		name, err := ShortcutChord(raw)
		if err != nil {
			reason := ""
			if strings.Contains(err.Error(), " is reserved for gx:") {
				reason = err.Error()
			}
			return nil, &ShortcutProblem{key: key, reason: reason, chord: raw}
		}
		if _, ok := out[name]; ok {
			return nil, &ShortcutProblem{key: key, chord: raw}
		}
		field, reason, err := validateShortcut(entry.action)
		if err != nil {
			if field != "" {
				key += "." + field
			}
			return nil, &ShortcutProblem{key: key, reason: reason, chord: raw}
		}
		out[name] = entry.action
	}
	return out, nil
}

func Shortcuts(root string) (map[string]any, error) {
	raw, err := SettingsJSON(root)
	if err != nil || raw == nil {
		return nil, err
	}
	return documentShortcuts(raw)
}

func documentShortcuts(raw json.RawMessage) (map[string]any, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("expected a profile settings object")
	}
	return shortcutMap(obj["shortcuts"])
}

// ShortcutBindings holds the last usable map across profile edits.
type ShortcutBindings struct {
	Keys       map[string]any
	info       os.FileInfo
	changeTime int64
}

// Reload reads changed settings once. Temporary I/O failures leave the stamp
// alone so the next turn can retry.
func (b *ShortcutBindings) Reload(root string, startup bool) string {
	path := filepath.Join(root, SettingsFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		*b = ShortcutBindings{}
		return ""
	}
	if err != nil {
		return ""
	}
	changeTime := shortcutChangeTime(info)
	if b.info != nil && os.SameFile(b.info, info) && b.info.Size() == info.Size() && b.info.ModTime().Equal(info.ModTime()) && b.info.Mode() == info.Mode() && changeTime == b.changeTime {
		return ""
	}
	raw, err := readSettingsDocument(path)
	if err != nil {
		var readErr *SettingsReadError
		if !errors.As(err, &readErr) || !slices.Contains([]string{"StreamTooLong", "SyntaxError", "UnexpectedEndOfInput", "DuplicateField"}, readErr.Code) {
			return ""
		}
	}
	b.info, b.changeTime = info, changeTime
	if startup {
		raw = effectiveSettingsDocument(raw)
	}
	if err == nil {
		var keys map[string]any
		keys, err = documentShortcuts(raw)
		if err == nil {
			// Preserve spelling in config output, but dispatch on protocol IDs.
			for _, action := range keys {
				if preset, ok := action.(map[string]any); ok {
					preset["provider"] = strings.ToLower(preset["provider"].(string))
				}
			}
			b.Keys = keys
			return ""
		}
	}
	outcome := "; no shortcuts are active"
	if len(b.Keys) > 0 {
		outcome = "; your previous shortcuts stay active"
	}
	var problem *ShortcutProblem
	if errors.As(err, &problem) && problem.chord != "" {
		notice := `profile shortcut "` + printableShortcutText(problem.chord, 64) + `" is invalid`
		if problem.reason != "" {
			notice += "; " + printableShortcutText(problem.reason, 256)
		}
		return notice + outcome
	}
	return "profile shortcuts could not be read" + outcome
}

func printableShortcutText(value string, limit int) string {
	b := []byte(value[:min(len(value), limit)])
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}

func SetShortcut(root, chord string, value any) (bool, error) {
	name, err := ShortcutChord(chord)
	if err != nil {
		// A malformed stored chord can still be removed by its exact spelling.
		if value == nil && chord != "" {
			name = chord
		} else {
			return false, err
		}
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
			if key, err := ShortcutChord(old); old == name || err == nil && key == name {
				if value != nil {
					return false, ErrShortcutOccupied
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
		raw, err := json.Marshal(m)
		if err != nil {
			return false, err
		}
		_, err = shortcutMap(raw)
		return err == nil, err
	})
}
