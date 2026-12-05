package terminal

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type tabState uint8

const (
	tabIdle tabState = iota
	tabWorking
	tabBlocked
	tabFailed
)

var spinnerFrames = [...]string{"⠋ ", "⠸ ", "⠴ ", "⠇ "}

const clearTitle = "\x1b]0;\x1b\\"
const clearProgress = "\x1b]9;4;0;0\x1b\\"

type tabActivity struct {
	base, lastTitle         string
	state                   tabState
	frame                   int
	progress                bool
	nextFrame, nextProgress time.Time
}

func tabBase(title, fallback string) string {
	base := fallback
	if title != "" {
		base = title
		if len(title) <= 256 {
			base = "gx / " + title
		}
	}
	base = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(base, ""))
	if len(base) > 124 {
		n := 121
		for !utf8.RuneStart(base[n]) {
			n--
		}
		base = base[:n] + "..."
	}
	return base
}

func workspaceTab(repo string) string {
	dir := filepath.Base(repo)
	if dir == "" || dir == "." || dir == string(os.PathSeparator) {
		dir = "workspace"
	}
	return "gx v" + strings.TrimPrefix(terminalBuild(), "v") + " | " + dir
}

// update emits changed OSC frames and schedules only the next visible change.
func (a *tabActivity) update(now time.Time, state tabState) (string, time.Time) {
	changed := a.state != state
	a.state = state
	prefix := ""
	if state == tabWorking {
		if changed {
			a.frame = 0
			a.nextFrame = now.Add(time.Second)
		} else if !now.Before(a.nextFrame) {
			a.frame = (a.frame + 1) % len(spinnerFrames)
			a.nextFrame = now.Add(time.Second)
		}
		prefix = spinnerFrames[a.frame]
	} else {
		a.nextFrame = time.Time{}
		if state == tabBlocked {
			prefix = "? "
		} else if state == tabFailed {
			prefix = "✗ "
		}
	}
	var wire string
	title := prefix + a.base
	if title != a.lastTitle {
		wire = "\x1b]0;" + title + "\x1b\\"
		a.lastTitle = title
	}
	if a.progress && (changed || !a.nextProgress.IsZero() && !now.Before(a.nextProgress)) {
		wire += [...]string{clearProgress, "\x1b]9;4;3;0\x1b\\", "\x1b]9;4;4;100\x1b\\", "\x1b]9;4;2;100\x1b\\"}[state]
		a.nextProgress = time.Time{}
		if state == tabWorking || state == tabBlocked {
			a.nextProgress = now.Add(5 * time.Second)
		}
	}
	wake := a.nextFrame
	if wake.IsZero() || !a.nextProgress.IsZero() && a.nextProgress.Before(wake) {
		wake = a.nextProgress
	}
	return wire, wake
}

var versionPrefix = regexp.MustCompile(`^([0-9]+)\.([0-9]+)(?:\.([0-9]+))?`)

func progressVersion(raw string, floor [3]uint32) bool {
	m := versionPrefix.FindStringSubmatch(raw)
	if m == nil || strings.HasPrefix(raw[len(m[0]):], ".") && m[3] == "" {
		return false
	}
	var version [3]uint32
	for i, s := range m[1:] {
		if s != "" {
			v, err := strconv.ParseUint(s, 10, 32)
			if err != nil {
				return false
			}
			version[i] = uint32(v)
		}
	}
	for i, n := range version {
		if n != floor[i] {
			return n > floor[i]
		}
	}
	return true
}

func supportsTabProgress(get func(string) string) bool {
	term, program, version := get("TERM"), strings.ToLower(get("TERM_PROGRAM")), get("TERM_PROGRAM_VERSION")
	if term == "dumb" || strings.HasPrefix(term, "tmux") || strings.HasPrefix(term, "screen") || get("TMUX") != "" || get("STY") != "" || get("ZELLIJ") != "" {
		return false
	}
	if strings.EqualFold(term, "xterm-kitty") || program == "kitty" || program == "" && get("KITTY_WINDOW_ID") != "" {
		return (program == "kitty" || program == "") && progressVersion(version, [3]uint32{0, 38, 0})
	}
	if program == "wezterm" || program == "" && get("WEZTERM_EXECUTABLE") != "" {
		if len(version) < 8 || len(version) > 8 && !strings.ContainsRune("-._+", rune(version[8])) {
			return false
		}
		date, err := strconv.ParseUint(version[:8], 10, 32)
		return err == nil && date >= 20250210 && date/100%100 >= 1 && date/100%100 <= 12 && date%100 >= 1 && date%100 <= 31
	}
	iterm := strings.EqualFold(get("LC_TERMINAL"), "iTerm2")
	switch program {
	case "ghostty":
		return version == "" || version[0] < '0' || version[0] > '9' || progressVersion(version, [3]uint32{1, 2, 0})
	case "iterm.app":
		if version == "" && iterm {
			version = get("LC_TERMINAL_VERSION")
		}
		return progressVersion(version, [3]uint32{3, 6, 6})
	case "vscode":
		return true
	case "":
	default:
		return false
	}
	if get("WT_SESSION") != "" || strings.EqualFold(get("ConEmuANSI"), "on") || get("ConEmuPID") != "" || get("ConEmuTask") != "" || strings.EqualFold(term, "xterm-ghostty") {
		return true
	}
	if iterm {
		return progressVersion(get("LC_TERMINAL_VERSION"), [3]uint32{3, 6, 6})
	}
	v, err := strconv.ParseUint(get("VTE_VERSION"), 10, 32)
	return err == nil && v >= 7900
}
