package session

import (
	"fmt"
	"strconv"

	"strings"
)

type CompactionFollowUp struct {
	Prompt  string
	missing map[int]bool
	earlier bool
}

// Follow up once for completed turns with tool work but no in-between note,
// or for a folded ledger whose summary the first response left out.
func (s *Session) CompactionFollowUp(start, end int, notes string) CompactionFollowUp {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state
	var plan CompactionFollowUp
	if start < 0 || end <= start || end > len(state.Messages) {
		return plan
	}
	type turn struct{ number, user, from, to, firstTool, lastTool int }
	var turns []turn
	number, user, tools := 0, 0, 0
	for i, m := range state.Messages[:end] {
		if m.Role == "user" {
			number++
			user = i
		}
		if i >= start {
			if len(turns) == 0 || turns[len(turns)-1].number != number {
				turns = append(turns, turn{number: number, user: user, from: i, firstTool: tools + 1})
			}
			t := &turns[len(turns)-1]
			t.to = i + 1
			t.lastTool = tools + len(m.Calls)
		}
		tools += len(m.Calls)
	}
	src := noteSources{firstTurn: turns[0].number, lastTurn: number, firstTool: turns[0].firstTool, lastTool: tools}
	rest, works, _ := splitWorkNotes(notes, src)
	_, proposed := splitLedger(rest)
	plan.missing = map[int]bool{}
	shown := make([]bool, len(turns))
	var prompt strings.Builder
	for i, t := range turns {
		open := t.to == end && state.Messages[end-1].Role == "tool" && (end == len(state.Messages) || state.Messages[end].Role != "user")
		if open || t.lastTool < t.firstTool || works[t.number] != "" {
			continue
		}
		plan.missing[t.number] = true
		fmt.Fprintf(&prompt, "Write the missing In between: note for Turn %d and any missing tool notes T%d through T%d.\n", t.number, t.firstTool, t.lastTool)
		for j := max(0, i-2); j < min(len(shown), i+3); j++ {
			shown[j] = true
		}
	}
	folded := start > 0 && !s.memory && len(state.Checkpoints) > 0
	plan.earlier = folded && earlierSummary(notes) == ""
	if plan.earlier {
		prompt.WriteString("Write an Earlier: summary of the previous compaction.\n")
		prompt.WriteString(clipNote(ledgerText(state, len(state.Checkpoints)-1), 16000))
		prompt.WriteByte('\n')
	}
	if len(plan.missing) == 0 && !plan.earlier {
		return plan
	}
	prompt.WriteString("Keep the first response's entries. Add only new entries, with new IDs.\n")
	existing := visibleEntries(state.Checkpoints)
	entries := numberEntries(state.Checkpoints, proposed)
	writeEntries(&prompt, append(existing, entries...))
	highest, _ := entryHistory(state.Checkpoints)
	for _, e := range entries {
		n, _ := strconv.Atoi(e.ID[1:])
		highest[e.ID[0]] = max(highest[e.ID[0]], n)
	}
	prompt.WriteString("Next IDs:")
	for _, k := range []byte("RFDSO") {
		fmt.Fprintf(&prompt, " %c%d", k, highest[k]+1)
	}
	prompt.WriteByte('\n')
	// Divide the excerpt budget across shown messages; the full transcript
	// stays in the session regardless of the size of a missed turn.
	count := 0
	for i, t := range turns {
		if shown[i] {
			count += t.to - t.from + max(0, t.lastTool-t.firstTool+1) + 1
		}
	}
	budget := min(4096, 48000/max(1, count))
	for i, t := range turns {
		if !shown[i] {
			continue
		}
		fmt.Fprintf(&prompt, "\nTurn %d\nUser: %s\n", t.number, clipNote(state.Messages[t.user].Content, budget))
		n := t.firstTool
		for _, m := range state.Messages[t.from:t.to] {
			if m.Role != "user" && m.Content != "" {
				fmt.Fprintf(&prompt, "%s %s: %s\n", m.Role, m.ToolCallID, clipNote(m.Content, budget))
			}
			for _, call := range m.Calls {
				fmt.Fprintf(&prompt, "T%d %s (%s): %s\n", n, call.Name, call.ID, clipNote(call.Arguments, budget))
				n++
			}
		}
	}
	plan.Prompt = prompt.String()
	return plan
}

func earlierSummary(text string) string {
	var lines []string
	collecting := false
	for _, line := range strings.Split(text, "\n") {
		plain := strings.ReplaceAll(strings.TrimLeft(strings.TrimSpace(line), "#-*> \t"), "**", "")
		key, rest, _ := strings.Cut(plain, ":")
		if strings.EqualFold(key, "Earlier") || strings.EqualFold(key, "Earlier summary") {
			collecting = true
			plain = strings.TrimSpace(rest)
		} else if collecting && (sectionStart.MatchString(plain) || turnHeading.MatchString(plain)) {
			break
		}
		if collecting && plain != "" {
			lines = append(lines, plain)
		}
	}
	summary := strings.Join(lines, "\n")
	if strings.EqualFold(strings.TrimSuffix(summary, "."), "none") {
		return ""
	}
	return summary
}
