package terminal

import (
	"encoding/base64"
	"fmt"
	"strings"
	"unicode/utf8"

	"gx/internal/agent"
)

const (
	programPrefix      = "\x1b]7501;state="
	programEnd         = ":app=gx\x1b\\"
	programIdle        = programPrefix + "idle" + programEnd
	programWorking     = programPrefix + "working" + programEnd
	programDone        = programPrefix + "done" + programEnd
	programError       = programPrefix + "error" + programEnd
	clearProgramStatus = programPrefix + "clear\x1b\\"
)

func permissionStatus(prompt agent.ApprovalPrompt) string {
	var labels []string
	for i, choice := range newApprovalMenu(prompt.SessionScope).choices {
		labels = append(labels, fmt.Sprintf("[%d] %s", i+1, choice.label))
	}
	choices := strings.Join(labels, " ")
	message := statusLine(prompt.Label, 2048-1-len(choices))
	if message != "" {
		message += " "
	}
	message += choices
	return blockedStatus("permission", message)
}

func blockedStatus(kind, message string) string {
	return programPrefix + "blocked:kind=" + kind + ":app=gx:msg=" + base64.StdEncoding.EncodeToString([]byte(message)) + "\x1b\\"
}

// Keep each label on one line and truncate at a UTF-8 boundary.
func statusLine(raw string, limit int) string {
	var line strings.Builder
	space := false
	for len(raw) > 0 {
		r, n := utf8.DecodeRuneInString(raw)
		raw = raw[n:]
		if r == utf8.RuneError && n == 1 {
			continue
		}
		if r <= ' ' || (r >= 0x7f && r <= 0x9f) {
			space = line.Len() > 0
			continue
		}
		needed := n
		if space {
			needed++
		}
		if line.Len()+needed > limit {
			text := line.String()
			end := min(len(text), limit-3)
			for end < len(text) && !utf8.RuneStart(text[end]) {
				end--
			}
			return text[:end] + "..."
		}
		if space {
			line.WriteByte(' ')
			space = false
		}
		line.WriteRune(r)
	}
	return line.String()
}
