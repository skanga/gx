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
func detectBackground(out io.Writer, events <-chan inputEvent, pending chan<- inputEvent) *bool {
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

func backgroundReply(body string) (bool, bool) {
	rgb, ok := strings.CutPrefix(body, "11;rgb:")
	if !ok || len(rgb) > 14 {
		return false, false
	}
	parts := strings.Split(rgb, "/")
	if len(parts) != 3 {
		return false, false
	}
	luminance := 0
	for i, part := range parts {
		if len(part) < 1 || len(part) > 4 {
			return false, false
		}
		value, err := strconv.ParseUint(part, 16, 16)
		if err != nil {
			return false, false
		}
		channel := int(value * 65535 / ((1 << (4 * len(part))) - 1))
		luminance += channel * [3]int{299, 587, 114}[i]
	}
	return luminance/1000 > 32768, true
}
