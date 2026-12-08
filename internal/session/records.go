package session

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/model"
)

// Only messages covered by a checkpoint can acquire archive record IDs.
// Deriving them from transcript order preserves the IDs on reopen and fork.
func archiveRecord(state snapshot, handle string) (string, bool) {
	id := strings.ToUpper(handle)
	if saved := compactedFilenameID(handle); saved != "" {
		id = saved
	}
	if len(id) < 2 {
		return "", false
	}
	n, err := strconv.Atoi(id[1:])
	if err != nil || n < 1 || strconv.Itoa(n) != id[1:] || len(state.Checkpoints) == 0 {
		return "", false
	}
	for i := len(state.Checkpoints) - 1; i >= 0; i-- {
		if c := state.Checkpoints[i]; c.FX != nil {
			if text, ok := c.FX.Records[id]; ok {
				return text, true
			}
		}
	}
	last := state.Checkpoints[len(state.Checkpoints)-1]
	if last.FX != nil {
		return "", false
	}
	switch id[0] {
	case 'L':
		if n >= len(state.Checkpoints) || !last.Folded {
			return "", false
		}
		return fmt.Sprintf("L%d earlier compaction\n%s", n, ledgerText(state, n-1)), true
	case 'T', 'M':
	default:
		return "", false
	}
	var result string
	visitTranscriptRecords(state, id[0], n, func(kind byte, number int, text string) { result = text })
	return result, result != ""
}

// A zero kind or number selects every record. Searching and opening a
// record use the same transcript boundaries, numbering and text.
func visitTranscriptRecords(state snapshot, kind byte, number int, visit func(byte, int, string)) {
	if len(state.Checkpoints) == 0 {
		return
	}
	messages := state.Messages[:state.Checkpoints[len(state.Checkpoints)-1].End]
	turn, tool := 0, 0
	var b strings.Builder
	for i, m := range messages {
		if m.Role == "user" {
			if b.Len() > 0 {
				visit('M', turn, b.String())
				b.Reset()
			}
			turn++
			if kind != 'T' && (number == 0 || turn == number) {
				fmt.Fprintf(&b, "M%d turn: %s\nUser %d:\n%s\n", turn, indexTitle(m.Content), turn, m.Content)
				if m.SkillContext != "" {
					b.WriteString(m.SkillContext)
					b.WriteByte('\n')
				}
				for _, image := range m.Images {
					fmt.Fprintf(&b, "Attachment: %s\n", image.Name)
				}
			}
		}
		if b.Len() > 0 && m.Role == "steering" {
			label := "User steering"
			if m.ParentFeedbackID != "" {
				label = "Parent feedback"
			} else if m.ChildMail {
				label = "Subagent message"
			}
			fmt.Fprintf(&b, "\n%s:\n%s\n", label, m.Content)
		}
		if b.Len() > 0 && m.InterruptedReply != "" {
			fmt.Fprintf(&b, "\nInterrupted assistant reply:\n%s\n", m.InterruptedReply)
		}
		if m.Role != "assistant" {
			continue
		}
		if b.Len() > 0 && m.Content != "" {
			fmt.Fprintf(&b, "\nAssistant:\n%s\n", m.Content)
		}
		for _, call := range m.Calls {
			tool++
			if kind != 'M' && (number == 0 || tool == number) {
				visit('T', tool, toolRecord(tool, call, messages[i+1:]))
			}
			if b.Len() > 0 {
				fmt.Fprintf(&b, "[T%d %s]\n", tool, call.Name)
			}
		}
	}
	if b.Len() > 0 {
		visit('M', turn, b.String())
	}
}

func indexTitle(text string) string {
	var b strings.Builder
	space := false
	for _, r := range text {
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if b.Len()+utf8.RuneLen(r)+1 > 240 {
			break
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func toolRecord(number int, call model.Call, tail []model.Message) string {
	title := fmt.Sprintf("T%d %s", number, call.Name)
	if values := argumentTitle(call.Arguments); values != "" {
		title += ": " + values
	}
	for _, m := range tail {
		if m.Role != "tool" {
			break
		}
		if m.ToolCallID == call.ID {
			return fmt.Sprintf("%s\nCall ID: %s\n\nArguments:\n%s\n\nResult:\n%s\n", title, call.ID, call.Arguments, m.Content)
		}
	}
	return fmt.Sprintf("%s\nCall ID: %s\n\nArguments:\n%s\n\nResult: (not recorded)\n", title, call.ID, call.Arguments)
}

func ledgerText(state snapshot, index int) string {
	state.Checkpoints = state.Checkpoints[:index+1]
	var b strings.Builder
	for _, m := range checkpointHistory(state) {
		if m.ReplayFallback != "" {
			m.Role, m.Content = "user", m.ReplayFallback
		}
		fmt.Fprintf(&b, "%s: %s\n", m.Role, m.Content)
	}
	return b.String()
}

// Preserve argument order so paths and commands appear as supplied in search titles.
func argumentTitle(arguments string) string {
	d := json.NewDecoder(strings.NewReader(arguments))
	var values strings.Builder
	for values.Len() < 240 {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return indexTitle(arguments)
		}
		value, ok := token.(string)
		if !ok || strings.HasPrefix(strings.TrimLeft(arguments[d.InputOffset():], " \r\n\t"), ":") {
			continue
		}
		if values.Len() > 0 {
			values.WriteByte(' ')
		}
		values.WriteString(indexTitle(value))
	}
	return indexTitle(values.String())
}
