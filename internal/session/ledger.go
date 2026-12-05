package session

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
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
	b.WriteString("Write a work summary. For each turn with tool calls use a Turn <number> heading, an In between: line describing the work, then T<number>: lines explaining why each tool ran and what it showed. A consecutive run may share one T<first>–T<last>: line. Follow with only new entries under Rules, Facts, Decisions, Status and Open. Start each entry with its section letter (R, F, D, S or O), number and source, e.g. F1 (T1): finding. Quote the user's rules verbatim. In a completed ask_user_question batch, the answer fields contain the user's choices. The questions and unselected options come from the assistant. Explain decisions. End a changed or resolved entry with 'replaces' and the older ID. Omit empty sections. Preserve earlier decisions still in force in your narrative.")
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

var sourceID = regexp.MustCompile(`\b(?:([MTL])|(?i:turn) )([0-9]+)\b`)
var rangeEnd = regexp.MustCompile(`^(?:–|-| to )([MT]?)([0-9]+)\b`)

type sourceRef struct {
	kind        string
	first, last int
}

func ledgerSources(text string) []sourceRef {
	var refs []sourceRef
	// Match against the original text so the word boundary sees the preceding byte.
	end := 0
	for _, loc := range sourceID.FindAllStringSubmatchIndex(text, -1) {
		if loc[0] < end {
			continue
		}
		kind := "M"
		if loc[2] >= 0 {
			kind = text[loc[2]:loc[3]]
		}
		first, err := strconv.Atoi(text[loc[4]:loc[5]])
		if err != nil {
			continue
		}
		last := first
		end = loc[1]
		if loc[2] >= 0 && kind != "L" {
			if upper := rangeEnd.FindStringSubmatch(text[end:]); upper != nil && (upper[1] == "" || upper[1] == kind) {
				if n, err := strconv.Atoi(upper[2]); err == nil && n > first {
					last = n
					end += len(upper[0])
				}
			}
		}
		refs = append(refs, sourceRef{kind, first, last})
	}
	return refs
}

func (r sourceRef) overlaps(first, last int) bool {
	return first <= last && r.first <= last && r.last >= first
}

func (r sourceRef) diagnostic(limit int) string {
	if r.first == 0 {
		return "unknown source " + r.kind + "0"
	}
	if r.last > limit {
		return fmt.Sprintf("unknown source %s%d", r.kind, r.last)
	}
	return ""
}

var quotedRule = regexp.MustCompile(`"([^"]*)"|“([^”]*)”`)

// The entire batch must match the question tool's ordered result format.
// Questions and option descriptions originate with the model.
func questionAnswerWords(result string) []string {
	var batch []map[string]json.RawMessage
	if json.Unmarshal([]byte(result), &batch) != nil || len(batch) == 0 || len(batch) > 20 {
		return nil
	}
	answers := make([]string, len(batch))
	for i, item := range batch {
		for _, key := range []string{"question", "answer"} {
			raw := item[key]
			if len(raw) == 0 || raw[0] != '"' {
				return nil
			}
		}
		if json.Unmarshal(item["answer"], &answers[i]) != nil {
			return nil
		}
	}
	return answers
}

// Diagnostics travel with the entry into its archived ledger. Its original
// wording stays available for exact duplicate and replacement checks.
func checkLedgerEntries(state snapshot, end int, entries []ledgerEntry, evidence noteSources) {
	if len(entries) == 0 {
		return
	}
	limits := map[string]int{"L": len(state.Checkpoints)}
	for _, m := range state.Messages[:end] {
		if m.Role == "user" {
			limits["M"]++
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
		sources := ledgerSources(e.Text)
		if len(sources) == 0 && !strings.Contains(strings.ToLower(e.Text), "turn in progress") {
			issues = append(issues, "no source")
		}
		for _, source := range sources {
			if issue := source.diagnostic(limits[source.kind]); issue != "" {
				issues = append(issues, issue)
			}
		}
		if e.ID[0] == 'R' {
			if issue := ruleQuoteIssue(e.Text, evidence.users); issue != "" {
				issues = append(issues, issue)
			}
		}
		if e.ID[0] != 'R' {
			current := false
			tool, count := 0, 0
			for _, src := range sources {
				switch src.kind {
				case "M":
					current = current || src.overlaps(evidence.firstTurn, evidence.lastTurn)
				case "T":
					count++
					if src.first == src.last {
						tool = src.first
					}
					current = current || src.overlaps(evidence.firstTool, evidence.lastTool)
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
func ruleQuoteIssue(rule string, users []string) string {
	hasQuote := false
	for _, quote := range quotedRule.FindAllStringSubmatch(rule, -1) {
		phrase := normalizeWords(strings.TrimRight(quote[1]+quote[2], " ,.;:!?"))
		if phrase == "" {
			continue
		}
		hasQuote = true
		if !slices.ContainsFunc(users, func(words string) bool { return strings.Contains(words, phrase) }) {
			return "not the user's exact words"
		}
	}
	if !hasQuote {
		return "no quote of the user's words"
	}
	return ""
}

// fx compares ASCII letters case-insensitively and folds runs of ASCII whitespace.
func normalizeWords(text string) string {
	var b strings.Builder
	space := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == ' ' || ('\t' <= c && c <= '\r') {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}
