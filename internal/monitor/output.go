package monitor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/model"
)

const (
	maxLines        = 20
	maxEventBytes   = 2048
	maxPendingBytes = 64 << 10
	EventGap        = 10 * time.Second
)

// DeliveryGap uses fx's test timing convention so terminal tests can exercise
// multiple event windows without waiting ten seconds per window.
func DeliveryGap() time.Duration {
	ms, err := strconv.ParseInt(os.Getenv("GX_TEST_MONITOR_GAP_MS"), 10, 64)
	if err != nil || ms < 100 || ms > int64((1<<63-1)/time.Millisecond) {
		return EventGap
	}
	return time.Duration(ms) * time.Millisecond
}

// Observe receives a shell output delta at poll time. An ending is posted
// immediately, including any output accumulated during the event gap.
func (e *Events) Observe(delta string, result *model.CommandResult, now time.Time, gap time.Duration) {
	if e.ended {
		return
	}
	if result == nil && e.lastText != "" && !now.Before(e.lastAt) && now.Sub(e.lastAt) < gap {
		room := maxPendingBytes - len(e.pending)
		e.pending = append(e.pending, delta[:min(len(delta), room)]...)
		return
	}
	if len(e.pending) > 0 {
		delta = string(e.pending) + delta
		e.pending = e.pending[:0]
	}
	text := compose(delta)
	if result != nil {
		e.ended = true
		if text != "" {
			text += "\n"
		}
		text += "monitor ended: the command " + termination(result)
	} else if text == "" {
		return
	}
	e.lastAt = now
	if result == nil && text == e.lastText {
		return
	}
	e.lastText = text
	e.Hold(text, now)
}

func compose(raw string) string {
	raw = strings.TrimRight(raw, "\r\n")
	total := strings.Count(raw, "\n") + 1
	kept := raw
	if len(kept) > maxEventBytes {
		end := maxEventBytes
		if i := strings.LastIndexByte(kept[:end+1], '\n'); i >= 0 {
			end = i
		} else {
			for end > 0 && kept[end]&0xc0 == 0x80 {
				end--
			}
		}
		kept = kept[:end]
	}
	lines := strings.SplitN(kept, "\n", maxLines+1)
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	// fx trims trailing CR/LF from the retained prefix before encoding.
	for len(lines) > 1 && strings.TrimRight(lines[len(lines)-1], "\r") == "" {
		lines = lines[:len(lines)-1]
	}
	var b strings.Builder
	emitted := 0
	for _, line := range lines {
		room := maxEventBytes - b.Len()
		if emitted > 0 {
			room--
		}
		if room <= 0 {
			break
		}
		safe, truncated := safeLine(strings.TrimRight(line, "\r"), room)
		if emitted > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(safe)
		emitted++
		if truncated {
			break
		}
	}
	if more := total - emitted; more > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		noun := "lines"
		if more == 1 {
			noun = "line"
		}
		fmt.Fprintf(&b, "+%d more %s", more, noun)
	}
	return b.String()
}

// Label is the bounded, terminal-safe name displayed for a monitor sender.
func Label(raw string) string {
	text, _ := safeLine(raw, 64)
	return text
}

func safeLine(raw string, limit int) (string, bool) {
	var out strings.Builder
	boundary := 0
	for len(raw) > 0 {
		r, n := utf8.DecodeRuneInString(raw)
		token := raw[:n]
		switch {
		case r < 0x20 || r == 0x7f || r == utf8.RuneError && n == 1:
			token = fmt.Sprintf("\\x%02x", raw[0])
		case r >= 0x80 && r <= 0x9f, r >= 0x200b && r <= 0x200f, r >= 0x2028 && r <= 0x202e, r >= 0x2060 && r <= 0x206f, r == 0xfeff:
			token = fmt.Sprintf("\\u{%04x}", r)
		}
		if out.Len()+len(token) > limit {
			return out.String()[:boundary] + "..."[:min(3, limit)], true
		}
		out.WriteString(token)
		if out.Len() <= limit-3 {
			boundary = out.Len()
		}
		raw = raw[n:]
	}
	return out.String(), false
}

func termination(result *model.CommandResult) string {
	if result.Signal != nil {
		return fmt.Sprintf("was killed by signal %d", *result.Signal)
	}
	if result.ExitCode != nil {
		return fmt.Sprintf("exited with code %d", *result.ExitCode)
	}
	return "is no longer running"
}

// EarlyExit describes a command that terminated during the two-second startup check.
func EarlyExit(delta string, result model.CommandResult) string {
	const prefix = "monitor not started: the command ended within 2 seconds"
	how := termination(&result)
	if body := compose(delta); body != "" {
		return prefix + "; it " + how + ". Its output:\n" + body
	}
	return prefix + " and printed nothing; it " + how + ". Fix the command, or run it with the shell tool to see why."
}

// CommandLabel flattens ASCII whitespace in a tool-supplied label and
// reserves room for the truncation marker at a complete character boundary.
func CommandLabel(raw string) string {
	// Split by bytes so invalid UTF-8 is preserved for safeLine to escape.
	var flat strings.Builder
	space := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == ' ' || c >= '\t' && c <= '\r' {
			space = flat.Len() > 0
			continue
		}
		if space {
			flat.WriteByte(' ')
			space = false
		}
		flat.WriteByte(c)
	}
	label, _ := safeLine(flat.String(), 48)
	return label
}
