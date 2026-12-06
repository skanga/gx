package terminal

import (
	"io"
	"strconv"
	"strings"
	"time"
)

const backgroundQuery = "\x1b]11;?\x1b\\\x1b[c"

// detectBackground runs after entering raw mode and before replaying the session.
// If typing precedes the reply, give the keystroke back to the normal input loop.
func detectBackground(out io.Writer, events <-chan inputEvent, pending chan<- inputEvent) *terminalBackground {
	if _, err := io.WriteString(out, backgroundQuery); err != nil {
		return nil
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case ev := <-events:
		if ev.background != nil {
			return ev.background
		}
		if !ev.deviceAttributes {
			pending <- ev
		}
		return nil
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
