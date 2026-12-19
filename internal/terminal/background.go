package terminal

import (
	"io"
	"strconv"
	"strings"
	"time"

	"gx/internal/profile"
)

const backgroundQuery = "\x1b]11;?\x1b\\\x1b[c"

// Keep keys typed during the probe in order, including any launch prompt or
// earlier input already waiting for the event loop.
func detectBackground(out io.Writer, events <-chan inputEvent, pending *chan inputEvent) *terminalBackground {
	if _, err := io.WriteString(out, backgroundQuery); err != nil {
		return nil
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return nil
		case ev := <-events:
			if ev.background != nil || ev.deviceAttributes {
				return ev.background
			}
			queueTerminalInput(pending, ev)
			if ev.eof {
				return nil
			}
		}
	}
}

func queueTerminalInput(pending *chan inputEvent, ev inputEvent) {
	// Reserve one additional slot for the launch prompt.
	if len(*pending)+1 >= cap(*pending) {
		queue := make(chan inputEvent, 2*cap(*pending))
		for len(*pending) > 0 {
			queue <- <-*pending
		}
		*pending = queue
	}
	*pending <- ev
}

type terminalBackground struct {
	rgb   [3]int
	light bool
}

func backgroundReply(body string) (terminalBackground, bool) {
	var bg terminalBackground
	rgb, ok := strings.CutPrefix(body, "11;rgb:")
	if !ok || len(rgb) > 14 {
		return bg, false
	}
	parts := strings.Split(rgb, "/")
	if len(parts) != 3 {
		return bg, false
	}
	luminance := 0
	for i, part := range parts {
		if len(part) < 1 || len(part) > 4 {
			return bg, false
		}
		value, err := strconv.ParseUint(part, 16, 16)
		if err != nil {
			return bg, false
		}
		channel := int(value * 65535 / ((1 << (4 * len(part))) - 1))
		bg.rgb[i] = channel >> 8
		luminance += channel * [3]int{299, 587, 114}[i]
	}
	bg.light = luminance/1000 > 32768
	return bg, true
}

func (t *Terminal) refreshBackgroundLocked(events <-chan inputEvent, pending *chan inputEvent) {
	if !t.colorEnabled() || !profile.NamedThemeFollowsBackground(t.currentTheme()) {
		return
	}
	bg := detectBackground(t.Out, events, pending)
	if bg != nil {
		t.setBackgroundLocked(bg, &bg.light)
	}
}

func (t *Terminal) setBackgroundLocked(bg *terminalBackground, light *bool) bool {
	if t.backgroundLight != nil && *t.backgroundLight == *light &&
		(t.terminalBG == nil && bg == nil || t.terminalBG != nil && bg != nil && *t.terminalBG == *bg) {
		return false
	}
	t.terminalBG, t.backgroundLight = bg, light
	_, source := profile.RequestTheme(t.Storage, "")
	var files profile.ThemeFiles
	// The old palette belongs to the previous background. If a sibling
	// fails to load, use the new mode's fallback and watch for repairs.
	palette, shown, _ := profile.ReadThemePalette(t.Storage, t.themeName, source, true, t.backgroundLight, &files, "")
	t.themeShown = shown
	t.themePalette, t.themeFiles = &palette, files
	t.assistantStream.renderer.palette = palette
	return true
}

const enableThemeReports = "\x1b[?2031h\x1b[?996n"
const disableThemeReports = "\x1b[?2031l"

// A device attributes reply fences off old replies before sampling the new
// background. A second fence confirms the sample belongs to this request.
type themeMonitor struct {
	ready       bool
	rearm       time.Time
	timeout     <-chan time.Time
	awaitingRGB bool
	newer       bool
	light       *bool
	sample      *terminalBackground
}

func (m *themeMonitor) probe(t *Terminal) {
	m.newer, m.awaitingRGB, m.sample = false, false, nil
	m.timeout = time.After(200 * time.Millisecond)
	_ = t.writeControl("\x1b[c")
}

func (m *themeMonitor) settle() {
	m.timeout = nil
	m.ready = true
}

func (m *themeMonitor) apply(t *Terminal) bool {
	bg, light := m.sample, m.light
	if bg != nil {
		light = &bg.light
	}
	m.ready, m.sample, m.light = false, nil, nil
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.setBackgroundLocked(bg, light) {
		return false
	}
	t.repaintThemeLocked()
	return true
}

func (m *themeMonitor) handle(t *Terminal, ev inputEvent) {
	if m.rearm.IsZero() {
		return
	}
	switch {
	case ev.schemeLight != nil:
		m.ready = false
		m.light = ev.schemeLight
		if m.timeout == nil {
			m.probe(t)
		} else {
			m.newer = true
		}
	case ev.deviceAttributes && m.timeout != nil:
		if !m.awaitingRGB {
			m.awaitingRGB, m.newer = true, false
			m.timeout = time.After(200 * time.Millisecond)
			_ = t.writeControl(backgroundQuery)
		} else if m.newer {
			m.probe(t)
		} else if m.sample != nil {
			m.settle()
		}
	case ev.background != nil && m.timeout != nil && m.awaitingRGB:
		m.sample = ev.background
	}
}
