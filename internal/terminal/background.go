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
			// Reserve one additional slot for the launch prompt.
			if len(*pending)+1 >= cap(*pending) {
				queue := make(chan inputEvent, 2*cap(*pending))
				for len(*pending) > 0 {
					queue <- <-*pending
				}
				*pending = queue
			}
			*pending <- ev
			if ev.eof {
				return nil
			}
		}
	}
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
	if bg == nil || t.terminalBG != nil && *bg == *t.terminalBG {
		return
	}
	t.terminalBG, t.backgroundLight = bg, &bg.light
	_, source := profile.RequestTheme(t.Storage, "")
	var files profile.ThemeFiles
	palette, notice := profile.ReadThemePalette(t.Storage, t.themeName, source, true, t.backgroundLight, &files, t.themeShown)
	if notice != "" && t.themeShown != "" {
		return
	}
	if notice == "" {
		t.themeShown = t.themeName
	}
	t.themePalette, t.themeFiles = &palette, files
	t.assistantStream.renderer.palette = palette
}
