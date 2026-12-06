package terminal

import (
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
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

// OSC 7501 terminals retain 64 records, including the root. Clear displaced
// records before claiming their slots so a blocked child can always be shown.
type childProgramRecords map[string]string

func (records childProgramRecords) update(children []agent.ActiveSubagent, waiting *question, pending []question) string {
	if len(records) == 0 && len(children) == 0 {
		return ""
	}
	next := make(map[string]string, min(len(children), 63))
	var changes strings.Builder
	for _, child := range children {
		if len(next) == 63 {
			break
		}
		if len(child.ID) == 0 || len(child.ID) > 32 || strings.Trim(child.ID, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.+-") != "" {
			continue
		}
		frame := childStatusFrame(child, waiting, pending)
		next[child.ID] = frame
		if records[child.ID] != frame {
			changes.WriteString(frame)
		}
	}
	var clears strings.Builder
	for _, id := range slices.Sorted(maps.Keys(records)) {
		if _, keep := next[id]; !keep {
			clears.WriteString(programPrefix + "clear:id=subagent/" + id + "\x1b\\")
			delete(records, id)
		}
	}
	maps.Copy(records, next)
	return clears.String() + changes.String()
}

// Use the same question projection and permission choices as the root record.
func childStatusFrame(child agent.ActiveSubagent, waiting *question, pending []question) string {
	frame := childActivityFrame(child, waiting, pending)
	fields := ":id=subagent/" + child.ID + ":app=gx"
	if title := statusLine(child.Name, 192); title != "" {
		fields += ":title=" + base64.StdEncoding.EncodeToString([]byte(title))
	}
	return strings.Replace(frame, ":app=gx", fields, 1)
}

func (q *question) programFrame() string {
	if q.batch != nil {
		return q.batch.status()
	}
	return q.status
}

func childActivityFrame(child agent.ActiveSubagent, waiting *question, pending []question) string {
	if child.Wait == "" {
		return programWorking
	}
	if waiting != nil && waiting.childID == child.ID && waiting.ctx.Err() == nil {
		return waiting.programFrame()
	}
	for i := range pending {
		q := &pending[i]
		if q.childID == child.ID && q.ctx.Err() == nil {
			return q.programFrame()
		}
	}
	return programPrefix + "blocked:kind=" + child.Wait + programEnd
}

// A child result belongs to the root record only if its turn ended while
// that conversation was on screen. Switching to an idle child starts at idle.
type screenProgramStatus struct {
	child   string
	seen    uint64
	settled string
}

func (screen *screenProgramStatus) childStatus(a *agent.Agent, id string, children []agent.ActiveSubagent, waiting *question, pending []question) string {
	working, end := a.ChildScreenState(id)
	if screen.child != id {
		screen.child, screen.seen, screen.settled = id, end.Turn, programIdle
	} else if end.Turn != 0 && end.Turn != screen.seen {
		screen.seen = end.Turn
		switch end.Outcome {
		case "completed":
			screen.settled = programDone
		case "failed":
			screen.settled = programError
		default:
			screen.settled = programIdle
		}
	}
	for _, child := range children {
		if child.ID == id {
			return childActivityFrame(child, waiting, pending)
		}
	}
	if working {
		return programWorking
	}
	return screen.settled
}
