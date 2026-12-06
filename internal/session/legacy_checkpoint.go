package session

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type legacyToolNote struct {
	Number *uint64
	Line   *string
	Why    string
}

type legacyTurnNote struct {
	Number uint64
	Users  []string
	Work   string
	Final  string
	First  uint64 `json:"first_tool"`
	Last   uint64 `json:"last_tool"`
	Tools  []legacyToolNote
}

type legacyUsed struct {
	Kind  string
	Name  *string
	Calls *uint64
	First uint64 `json:"first_tool"`
	Last  uint64 `json:"last_tool"`
}

type legacyCheckpoint struct {
	Earlier     string
	Entries     []struct{ ID, Text *string }
	Turns       []legacyTurnNote
	Open        *legacyTurnNote
	Used        []legacyUsed
	TurnCount   uint64 `json:"turn_count"`
	ToolCount   uint64 `json:"tool_count"`
	LedgerCount uint64 `json:"ledger_count"`
	Saved       bool
}

func recordRange(prefix string, first, last uint64) string {
	start := prefix + strconv.FormatUint(first, 10)
	if last <= first {
		return start
	}
	return start + "–" + prefix + strconv.FormatUint(last, 10)
}

func (t legacyTurnNote) write(b *strings.Builder, open bool) (marked, valid bool) {
	label := ""
	if open {
		b.WriteString("Turn in progress, whose first user message follows this:\n")
	} else if t.Number > 0 {
		label = " " + strconv.FormatUint(t.Number, 10)
		fmt.Fprintf(b, "Turn%s\n", label)
	}
	for i, user := range t.Users {
		fmt.Fprintf(b, "User%s", label)
		if open || i > 0 {
			b.WriteString(", added while the assistant worked")
		}
		fmt.Fprintf(b, ":\n%s\n\n", user)
	}
	if t.Work != "" {
		extra := ""
		if open {
			extra = " so far"
		}
		fmt.Fprintf(b, "Assistant%s, in between%s:\n%s\n\n", label, extra, t.Work)
	}
	marked = strings.Contains(t.Work, " [check: ")
	heading := "Tools"
	if open {
		heading = "Its tools so far"
	}
	if len(t.Tools) > 0 {
		fmt.Fprintf(b, "%s:\n", heading)
		for _, tool := range t.Tools {
			if tool.Number == nil || tool.Line == nil {
				return false, false
			}
			fmt.Fprintf(b, "  T%d %s", *tool.Number, *tool.Line)
			if tool.Why != "" {
				fmt.Fprintf(b, ": %s", tool.Why)
			}
			marked = marked || strings.Contains(tool.Why, " [check: ")
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	} else if t.First > 0 {
		fmt.Fprintf(b, "%s: %s\n\n", heading, recordRange("T", t.First, t.Last))
	}
	if !open && t.Final != "" {
		fmt.Fprintf(b, "Assistant%s, final reply:\n%s\n\n", label, t.Final)
	}
	return marked, true
}

func joinRecords(parts []string, conjunction string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	last := len(parts) - 1
	return strings.Join(parts[:last], ", ") + " " + conjunction + " " + parts[last]
}

func (p legacyCheckpoint) writeReferences(b *strings.Builder) {
	var ranges, examples []string
	for _, part := range []struct {
		count        uint64
		noun, prefix string
	}{
		{p.TurnCount, "turn", "M"}, {p.ToolCount, "tool call", "T"}, {p.LedgerCount, "earlier compaction", "L"},
	} {
		if part.count == 0 {
			continue
		}
		noun := part.noun
		if part.count != 1 {
			noun += "s"
		}
		ranges = append(ranges, noun+" "+recordRange(part.prefix, 1, part.count))
		examples = append(examples, part.prefix+strconv.FormatUint(part.count, 10))
	}
	if len(ranges) > 0 {
		fmt.Fprintf(b, "Saved word for word: %s. Search them by text, or open one by its ID (like %s), with read_tool_result.\n", joinRecords(ranges, "and"), joinRecords(examples, "or"))
	}
}

// Text renders an fx checkpoint for transcript display. JSON inspection keeps the saved payload.
func (s CompactedSummary) Text() string {
	raw, ok := strings.CutPrefix(s.Summary, "fx-compactor-v1\n")
	if !ok {
		return raw
	}
	p := legacyCheckpoint{Saved: true}
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") || json.Unmarshal([]byte(raw), &p) != nil || max(p.ToolCount, p.TurnCount, p.LedgerCount) > 1<<30 {
		return raw
	}
	var b strings.Builder
	b.WriteString("<compacted_conversation>\nThis is the earlier part of this conversation, compacted. The user's messages and the assistant's final replies shown here are exact. What the assistant did in between is summarized, and each tool call has a line saying what it was and what it showed.\n\n")
	if p.LedgerCount > 0 {
		fmt.Fprintf(&b, "Earlier compactions are saved whole as %s, with their exact messages, notes and entries; open one with read_tool_result when the work needs it.", recordRange("L", 1, p.LedgerCount))
		if p.Earlier != "" {
			fmt.Fprintf(&b, " In short:\n%s", p.Earlier)
		}
		b.WriteString("\n\n")
	} else if p.Earlier != "" {
		fmt.Fprintf(&b, "Earlier summary:\n%s\n\n", p.Earlier)
	}
	marked := false
	for _, turn := range p.Turns {
		check, ok := turn.write(&b, false)
		if !ok {
			return raw
		}
		marked = marked || check
	}
	if p.Open != nil {
		check, ok := p.Open.write(&b, true)
		if !ok {
			return raw
		}
		marked = marked || check
	}
	entryMarked, valid := p.writeEntries(&b)
	if !valid || !p.writeUsed(&b) {
		return raw
	}
	if marked || entryMarked {
		b.WriteString("A note or entry marked [check: ...] says something code could not confirm in the saved turns and tool calls; confirm it there before relying on it.\n")
	}
	if p.Saved {
		p.writeReferences(&b)
	}
	b.WriteString("</compacted_conversation>\n")
	return b.String()
}

func (p legacyCheckpoint) writeEntries(b *strings.Builder) (marked, valid bool) {
	entries := make([]ledgerEntry, len(p.Entries))
	for i, entry := range p.Entries {
		if entry.ID == nil || entry.Text == nil {
			return false, false
		}
		entries[i] = ledgerEntry{ID: *entry.ID, Text: *entry.Text}
		marked = marked || strings.Contains(*entry.Text, " [check: ")
	}
	replaced := replacedEntries(entries)
	for _, section := range []struct{ title, kinds string }{{"Rules of the session", "R"}, {"Facts of the session", "F"}, {"Decisions", "D"}, {"Status and open", "SO"}} {
		written := false
		for _, e := range entries {
			if e.ID == "" || !strings.Contains(section.kinds, e.ID[:1]) {
				continue
			}
			if !written {
				fmt.Fprintf(b, "%s:\n", section.title)
				written = true
			}
			b.WriteString(e.Text)
			if by := replaced[e.ID]; by != "" {
				fmt.Fprintf(b, " (replaced by %s)", by)
			}
			b.WriteByte('\n')
		}
		if written {
			b.WriteByte('\n')
		}
	}
	return marked, true
}

func (p legacyCheckpoint) writeUsed(b *strings.Builder) bool {
	if len(p.Used) > 0 {
		b.WriteString("Skills and MCP tools used:\n")
		for _, u := range p.Used {
			if u.Name == nil || (u.Kind != "mcp" && u.Kind != "skill") {
				return false
			}
			kind := u.Kind
			if kind == "mcp" {
				kind = "MCP tool"
			}
			fmt.Fprintf(b, "- %s %s: ", kind, *u.Name)
			if u.Calls == nil || *u.Calls == 1 {
				fmt.Fprintf(b, "1 call, T%d\n", u.First)
			} else {
				fmt.Fprintf(b, "%d calls, first T%d, last T%d\n", *u.Calls, u.First, u.Last)
			}
		}
		b.WriteByte('\n')
	}
	return true
}
