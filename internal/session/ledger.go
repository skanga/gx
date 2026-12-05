package session

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Checkpoints store only newly written entries. Their immutable IDs remain
// valid in the earlier ledger even after a later entry supersedes them.
type ledgerEntry struct {
	ID    string
	Text  string
	Check string `json:",omitempty"`
}

var entryStart = regexp.MustCompile(`^([RFDSO][0-9]+)([ (:].*)$`)
var replacementList = regexp.MustCompile(`(?i:\breplaces)\s+([RFDSO][0-9]+(?:(?:[,; ]+| +and +)[RFDSO][0-9]+)*)`)
var entryID = regexp.MustCompile(`[RFDSO][0-9]+`)
var copiedReplacement = regexp.MustCompile(` \(replaced by [RFDSO][0-9]+\)$`)

func splitLedger(text string) (string, []ledgerEntry) {
	sections := map[string]string{"rules": "R", "rules of the session": "R", "facts": "F", "facts of the session": "F", "decisions": "D", "status": "S", "open": "O", "status and open": "SO"}
	var lines []string
	var entries []ledgerEntry
	section := ""
	continuing := false
	for _, raw := range strings.Split(text, "\n") {
		plain := strings.ReplaceAll(strings.TrimLeft(strings.TrimSpace(raw), "#-*> \t"), "**", "")
		heading, after, _ := strings.Cut(plain, ":")
		if kinds, ok := sections[strings.ToLower(heading)]; ok {
			section = kinds
			continuing = false
			plain = strings.TrimSpace(after)
		} else if strings.EqualFold(heading, "Earlier") || strings.EqualFold(heading, "Work summary") {
			section = ""
			continuing = false
		}
		if section == "" {
			lines = append(lines, raw)
			continue
		}
		if plain == "" || strings.EqualFold(strings.TrimSuffix(plain, "."), "none") {
			continue
		}
		if match := entryStart.FindStringSubmatch(plain); match != nil && strings.Contains(section, match[1][:1]) {
			entries = append(entries, ledgerEntry{ID: match[1], Text: match[2]})
			continuing = true
		} else if continuing {
			entries[len(entries)-1].Text += " " + strings.TrimSpace(raw)
		} else {
			lines = append(lines, raw)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), entries
}

func entryHistory(checkpoints []Checkpoint) (map[byte]int, map[ledgerEntry]bool) {
	highest := map[byte]int{}
	seen := map[ledgerEntry]bool{}
	for _, c := range checkpoints {
		for _, e := range c.Entries {
			n, _ := strconv.Atoi(e.ID[1:])
			highest[e.ID[0]] = max(highest[e.ID[0]], n)
			e.Check = ""
			seen[e] = true
		}
	}
	return highest, seen
}

// Reserve all acceptable provider IDs before allocating replacements, so a
// collision cannot displace a valid ID later in the same reply.
func numberEntries(prior []Checkpoint, found []ledgerEntry) []ledgerEntry {
	before, seen := entryHistory(prior)
	next := map[byte]int{}
	for k, n := range before {
		next[k] = n
	}
	reserved := map[string]bool{}
	keep := make([]bool, len(found))
	var result []ledgerEntry
	for _, e := range found {
		if seen[e] || copiedReplacement.MatchString(e.Text) {
			continue
		}
		seen[e] = true
		k := e.ID[0]
		n, err := strconv.Atoi(e.ID[1:])
		if err == nil && n > before[k] && n-before[k] <= 1000 && !reserved[e.ID] {
			reserved[e.ID] = true
			next[k] = max(next[k], n)
			keep[len(result)] = true
		}
		result = append(result, e)
	}
	for i, e := range result {
		if !keep[i] {
			k := e.ID[0]
			next[k]++
			result[i].ID = fmt.Sprintf("%c%d", k, next[k])
		}
	}
	return result
}

func replacedEntries(entries []ledgerEntry) map[string]string {
	replaced := map[string]string{}
	for _, e := range entries {
		for _, list := range replacementList.FindAllStringSubmatch(e.Text, -1) {
			for _, id := range entryID.FindAllString(list[1], -1) {
				replaced[id] = e.ID
			}
		}
	}
	return replaced
}

func visibleEntries(checkpoints []Checkpoint) []ledgerEntry {
	var entries []ledgerEntry
	for _, c := range checkpoints {
		if c.Folded {
			replaced := replacedEntries(entries)
			kept := entries[:0]
			for _, e := range entries {
				if strings.Contains("RSO", e.ID[:1]) && replaced[e.ID] == "" {
					kept = append(kept, e)
				}
			}
			entries = kept
		}
		entries = append(entries, c.Entries...)
	}
	return entries
}

func writeEntries(b *strings.Builder, entries []ledgerEntry) {
	replaced := replacedEntries(entries)
	for _, section := range []struct{ heading, kinds string }{{"Rules of the session", "R"}, {"Facts of the session", "F"}, {"Decisions", "D"}, {"Status and open", "SO"}} {
		written := false
		for _, e := range entries {
			if !strings.Contains(section.kinds, e.ID[:1]) {
				continue
			}
			if !written {
				fmt.Fprintf(b, "%s:\n", section.heading)
				written = true
			}
			b.WriteString(e.ID + e.Text)
			if e.Check != "" {
				fmt.Fprintf(b, " [check: %s]", e.Check)
			}
			if id := replaced[e.ID]; id != "" {
				fmt.Fprintf(b, " (replaced by %s)", id)
			}
			b.WriteByte('\n')
		}
	}
}

func (s *Session) LedgerInstructions(start, end int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	b.WriteString("Write a work summary. For each turn with tool calls use a Turn <number> heading, an In between: line describing the work, then T<number>: lines explaining why each tool ran and what it showed. A consecutive run may share one T<first>–T<last>: line. Follow with only new entries under Rules, Facts, Decisions, Status and Open. Start each entry with its section letter (R, F, D, S or O), number and source, e.g. F1 (T1): finding. Quote the user's rules verbatim. Explain decisions. End a changed or resolved entry with 'replaces' and the older ID. Omit empty sections. Preserve earlier decisions still in force in your narrative.")
	if start > 0 && !s.memory {
		b.WriteString(" Write a separate Earlier: paragraph summarizing the folded checkpoint.")
	}
	highest, _ := entryHistory(s.state.Checkpoints)
	b.WriteString(" Next IDs:")
	for _, k := range []byte("RFDSO") {
		fmt.Fprintf(&b, " %c%d", k, highest[k]+1)
	}
	turns, tools := 0, 0
	for i, m := range s.state.Messages[:end] {
		if m.Role == "user" {
			turns++
			if i >= start {
				fmt.Fprintf(&b, "\nM%d: %s", turns, indexTitle(m.Content))
			}
		}
		for _, call := range m.Calls {
			tools++
			if i >= start {
				fmt.Fprintf(&b, "\nT%d: %s (%s)", tools, call.Name, call.ID)
			}
		}
	}
	return b.String()
}

var sourceID = regexp.MustCompile(`\b([MTL])([0-9]+)\b`)
var quotedRule = regexp.MustCompile(`"([^"]+)"|“([^”]+)”`)

// Diagnostics travel with the entry into its archived ledger. Its original
// wording stays available for exact duplicate and replacement checks.
func checkLedgerEntries(state snapshot, end int, entries []ledgerEntry, evidence noteSources) {
	if len(entries) == 0 {
		return
	}
	limits := map[string]int{"L": len(state.Checkpoints)}
	var users []string
	for _, m := range state.Messages[:end] {
		if m.Role == "user" {
			limits["M"]++
			users = append(users, m.Content)
		}
		limits["T"] += len(m.Calls)
	}
	known := map[string]bool{}
	for _, c := range state.Checkpoints {
		for _, e := range c.Entries {
			known[e.ID] = true
		}
	}
	for i, e := range entries {
		var issues []string
		sources := sourceID.FindAllStringSubmatch(e.Text, -1)
		if len(sources) == 0 && !strings.Contains(strings.ToLower(e.Text), "turn in progress") {
			issues = append(issues, "no source")
		}
		for _, source := range sources {
			n, err := strconv.Atoi(source[2])
			if err != nil || n < 1 || n > limits[source[1]] {
				issues = append(issues, "unknown source "+source[0])
			}
		}
		if e.ID[0] == 'R' {
			quotes := quotedRule.FindAllStringSubmatch(e.Text, -1)
			if len(quotes) == 0 {
				issues = append(issues, "no quote of the user's words")
			}
			for _, quote := range quotes {
				phrase := normalizeWords(strings.TrimRight(quote[1]+quote[2], " ,.;:!?"))
				present := false
				for _, u := range users {
					if phrase != "" && strings.Contains(normalizeWords(u), phrase) {
						present = true
						break
					}
				}
				if !present {
					issues = append(issues, "not the user's exact words")
					break
				}
			}
		}
		if e.ID[0] != 'R' {
			current := false
			tool, count := 0, 0
			for _, src := range sources {
				n, err := strconv.Atoi(src[2])
				if err != nil {
					continue
				}
				if src[1] == "M" && n >= evidence.firstTurn && n <= evidence.lastTurn {
					current = true
				}
				if src[1] == "T" {
					count++
					tool = n
					if n >= evidence.firstTool && n <= evidence.lastTool {
						current = true
					}
				}
			}
			if count != 1 {
				tool = 0
			}
			if current {
				issues = append(issues, evidence.diagnostics(e.Text, tool)...)
			}
		}
		for _, group := range replacementList.FindAllStringSubmatch(e.Text, -1) {
			for _, id := range entryID.FindAllString(group[1], -1) {
				if !known[id] {
					issues = append(issues, "replaces "+id+", which does not exist")
				}
			}
		}
		entries[i].Check = strings.Join(issues, "; ")
		known[e.ID] = true
	}
}
func normalizeWords(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}
