package terminal

import (
	"slices"
	"strconv"
	"strings"

	"gx/internal/model"
	"gx/internal/provider"
)

// shortcutReport identifies the physical chord before the composer interprets it.
func shortcutReport(seq string) (string, key) {
	if len(seq) < 2 || seq[0] != 27 {
		return "", 0
	}
	var name string
	bits := 0
	if len(seq) == 2 {
		b := seq[1]
		if b < 32 || b > 126 || b == '[' || b == 'O' {
			return "", 0
		}
		bits = 2
		if b >= 'A' && b <= 'Z' {
			bits |= 1
		}
		name = strings.ToLower(string(b))
		if b == ' ' {
			name = "space"
		}
	} else {
		if seq[1] != '[' && seq[1] != 'O' {
			return "", 0
		}
		final := seq[len(seq)-1]
		params := strings.Split(seq[2:len(seq)-1], ";")
		if len(params) > 1 {
			mod, event, _ := strings.Cut(params[1], ":")
			if event != "" && event != "1" && event != "2" {
				return "", 0
			}
			n, err := strconv.Atoi(mod)
			if err != nil || n < 1 || n > 256 {
				return "", 0
			}
			bits = (n - 1) & 63
		}
		code, _, _ := strings.Cut(params[0], ":")
		switch {
		case final == 'u' || final == '~' && code == "27" && len(params) == 3:
			if final == '~' {
				code = params[2]
			}
			n, err := strconv.Atoi(code)
			if err != nil {
				return "", 0
			}
			switch n {
			case 57426:
				name = "delete"
			case 57352, 57419:
				name = "up"
			case 57353, 57420:
				name = "down"
			case 57423:
				name = "home"
			case 57424:
				name = "end"
			case 13:
				name = "enter"
			case 9:
				name = "tab"
			case 127:
				name = "backspace"
			case 32:
				name = "space"
			default:
				if n < 33 || n > 126 {
					return "", 0
				}
				name = strings.ToLower(string(rune(n)))
			}
			if bits&14 == 0 {
				return "", 0
			}
		case final == '~':
			name = tildeShortcut[code]
		default:
			if (seq[1] != 'O' && final >= 'P' && final <= 'S') || code != "" && code != "1" {
				return "", 0
			}
			name = navigationShortcut[final]
		}
	}
	if name == "" || bits&48 != 0 {
		return "", 0
	}
	var motion [2]key
	switch {
	case bits&8 != 0 || bits&4 != 0 && bits&2 == 0 && (name == "home" || name == "end"):
		switch name {
		case "up", "home":
			motion = [2]key{draftStart, selectDraftStart}
		case "down", "end":
			motion = [2]key{draftEnd, selectDraftEnd}
		}
	case bits&2 != 0:
		switch name {
		case "up":
			motion = [2]key{paragraphUp, selectParagraphUp}
		case "down":
			motion = [2]key{paragraphDown, selectParagraphDown}
		}
	}
	fallback := motion[bits&1] // Shift extends the selection.
	switch {
	case bits&8 != 0 && name == "backspace":
		fallback = 21
	case bits&8 != 0 && name == "delete":
		fallback = 11
	case bits&6 != 0 && name == "backspace":
		fallback = deleteWordLeft
	case bits&6 != 0 && name == "delete":
		fallback = deleteWordRight
	case bits&4 != 0 && bits&3 == 0:
		switch name {
		case "f":
			fallback = 6
		case "u":
			fallback = 21
		case "j":
			fallback = 10
		case "k":
			fallback = 11
		case "w":
			fallback = 23
		}
	}
	var chord strings.Builder
	for _, m := range []struct {
		bit    int
		prefix string
	}{{4, "ctrl+"}, {2, "alt+"}, {1, "shift+"}, {8, "super+"}} {
		if bits&m.bit != 0 {
			chord.WriteString(m.prefix)
		}
	}
	chord.WriteString(name)
	return chord.String(), fallback
}

var navigationShortcut = map[byte]string{'A': "up", 'B': "down", 'C': "right", 'D': "left", 'H': "home", 'F': "end", 'P': "f1", 'Q': "f2", 'R': "f3", 'S': "f4"}
var tildeShortcut = map[string]string{"1": "home", "7": "home", "3": "delete", "4": "end", "8": "end", "5": "page_up", "6": "page_down", "11": "f1", "12": "f2", "13": "f3", "14": "f4", "15": "f5", "17": "f6", "18": "f7", "19": "f8", "20": "f9", "21": "f10", "23": "f11", "24": "f12"}

func (t *Terminal) applyShortcutPreset(client *provider.Client, catalog []provider.CatalogModel, preset map[string]any) {
	id := preset["model"].(string)
	effort, _ := model.ParseEffort(preset["effort"].(string))
	fast := preset["fast_mode"].(bool)
	for _, entry := range catalog {
		if entry.ID != id {
			continue
		}
		if effort != "auto" && (entry.Capabilities == nil || !slices.Contains(entry.Efforts, effort)) {
			t.print("Shortcut: " + id + " does not offer effort " + effort + ".\n")
			return
		}
		if fast && (entry.Capabilities == nil || !entry.Fast) {
			t.print("Shortcut: " + id + " does not offer fast mode.\n")
			return
		}
		t.applyModel(client, id, effort, &fast)
		return
	}
	t.print("Shortcut model is missing from the active catalog: " + id + "\n")
}
