package workspace

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"regexp"
	"strings"
	"unicode/utf8"

	"gx/internal/filetree"
	"gx/internal/gateway"
	"gx/internal/model"
)

var negatedMention = regexp.MustCompile(`(^|[^a-z0-9])(without|(not|don't|never)( use( the)?| apply| invoke| run| activate)?)$`)
var naturalInvocation = regexp.MustCompile(`^(use|apply|activate|invoke|run) (.+)$`)

func alphanumeric(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func normalizeSkillName(text string) string {
	return strings.ToLower(strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return r > 127 || !alphanumeric(byte(r))
	}), " "))
}

func naturalSkillRequest(prompt string) string {
	for i := 0; i < len(prompt); i++ {
		if prompt[i] == '$' || fileMentionAt(prompt, i) {
			prompt = prompt[:i]
			break
		}
	}
	prompt = strings.TrimLeft(prompt, " \t\r\n")
	if len(prompt) >= 6 && asciiLower(prompt[:6]) == "please" && (len(prompt) == 6 || !alphanumeric(prompt[6])) {
		prompt = strings.TrimLeft(prompt[6:], " \t\r\n,:")
	}
	first, _ := utf8.DecodeRuneInString(prompt)
	if prompt == "" || strings.ContainsRune("\"'`“‘", first) {
		return ""
	}
	m := naturalInvocation.FindStringSubmatch(normalizeSkillName(prompt))
	if m == nil {
		return ""
	}
	return m[2] + " "
}

func sigilMatches(rest, name string) bool {
	if name == "" || len(rest) < len(name) || asciiLower(rest[:len(name)]) != asciiLower(name) {
		return false
	}
	return len(rest) == len(name) || !(alphanumeric(rest[len(name)]) || rest[len(name)] == '-' || rest[len(name)] == '_')
}

// Skip one Markdown code span or fenced block, including an unclosed one.
func skillCodeEnd(text string, start int) int {
	mark := text[start]
	runEnd := func(i int) int {
		for i < len(text) && text[i] == mark {
			i++
		}
		return i
	}
	lineStart := func(i int) bool {
		j := i
		for j > 0 && i-j < 3 && text[j-1] == ' ' {
			j--
		}
		return j == 0 || text[j-1] == '\n'
	}
	lineTail := func(i int) string { line, _, _ := strings.Cut(text[i:], "\n"); return line }
	end := runEnd(start)
	width := end - start
	fence := width >= 3 && lineStart(start) && (mark == '~' || !strings.ContainsRune(lineTail(end), '`'))
	if !fence && mark == '~' {
		return end
	}
	for i := end; i < len(text); {
		delta := strings.IndexByte(text[i:], mark)
		if delta < 0 {
			break
		}
		i += delta
		end = runEnd(i)
		if (!fence && end-i == width) || (fence && end-i >= width && lineStart(i) && strings.Trim(lineTail(end), " \t\r") == "") {
			return end
		}
		i = end
	}
	return len(text)
}

func quotedEnd(text string, start int, close string) int {
	for i := start; i < len(text); i++ {
		if text[i] == '\\' {
			i++
			continue
		}
		if strings.HasPrefix(text[i:], close) {
			return i + len(close)
		}
	}
	return len(text)
}

func fileMentionAt(prompt string, i int) bool {
	return prompt[i] == '@' && (i == 0 || strings.ContainsRune(" \t\r\n([{<'\"`", rune(prompt[i-1])))
}

// A quoted picker path ends at a line break even if the closing quote is
// missing. After a closing quote, legacy shell-style suffixes can contain
// spaces inside quotes. Bare paths treat embedded quotes as filename bytes.
func fileMentionBounds(prompt string, start int) (pathEnd, tokenEnd int) {
	i := start + 1
	shellQuotes := i < len(prompt) && prompt[i] == '\''
	if i < len(prompt) && prompt[i] == '"' {
		i++
		for i < len(prompt) {
			switch prompt[i] {
			case '\r', '\n', '\t':
				return i, i
			case '\\':
				if i+1 < len(prompt) {
					if strings.IndexByte("\r\n\t", prompt[i+1]) >= 0 {
						return i, i
					}
					i++
				}
			case '"':
				return i, fileMentionTail(prompt, i+1, true)
			}
			i++
		}
		return i, i
	}
	end := fileMentionTail(prompt, i, shellQuotes)
	return end, end
}

func fileMentionEnd(prompt string, start int) int {
	_, end := fileMentionBounds(prompt, start)
	return end
}

// FileMentionQuery returns the decoded prefix at the cursor and the byte range
// to replace. Only a complete quoted mention replaces text after the cursor.
func FileMentionQuery(prompt string, cursor int) (string, int, int, bool) {
	if cursor < 0 || cursor > len(prompt) {
		return "", 0, 0, false
	}
	for i := 0; i < cursor; {
		if !fileMentionAt(prompt, i) {
			i++
			continue
		}
		pathEnd, tokenEnd := fileMentionBounds(prompt, i)
		if cursor > pathEnd {
			i = tokenEnd
			continue
		}
		first := i + 1
		quoted := first < len(prompt) && prompt[first] == '"'
		end := cursor
		if quoted {
			first++
			if cursor < first {
				break
			}
			if pathEnd < tokenEnd {
				if first == pathEnd || !filetree.SafeName(prompt[first:pathEnd]) || strings.Trim(prompt[pathEnd+1:tokenEnd], ",.;:!?") != "" {
					break
				}
				end = pathEnd + 1
			}
		}
		prefix := prompt[first:cursor]
		if !filetree.SafeName(prefix) || !quoted && strings.ContainsAny(prefix, " \t\r\n") {
			break
		}
		if quoted && strings.Contains(prefix, `\`) {
			var ok bool
			prefix, ok = decodeFilePrefix(prefix)
			if !ok {
				break
			}
		}
		return prefix, i, end, true
	}
	return "", 0, 0, false
}

func decodeFilePrefix(prefix string) (string, bool) {
	var decoded strings.Builder
	for i := 0; i < len(prefix); i++ {
		if prefix[i] == '\\' {
			i++
			if i == len(prefix) {
				return "", false
			}
		}
		decoded.WriteByte(prefix[i])
	}
	return decoded.String(), true
}

func fileMentionTail(text string, i int, shellQuotes bool) int {
	var quote byte
	for ; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '\\' && i+1 < len(text):
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case shellQuotes && (c == '"' || c == '\''):
			quote = c
		case strings.IndexByte(" \t\r\n", c) >= 0:
			return i
		}
	}
	return i
}

// SkillSigils yields rune offsets for dollar signs outside file mentions in
// [start, end). Scan from the beginning because a quoted path may start before
// the inserted text and continue through it.
func SkillSigils(prompt string, start, end int) iter.Seq[int] {
	return func(yield func(int) bool) {
		runeOffset, pathEnd := 0, 0
		for i, r := range prompt {
			if runeOffset >= end {
				return
			}
			if i >= pathEnd {
				if r == '@' && fileMentionAt(prompt, i) {
					pathEnd = fileMentionEnd(prompt, i)
				} else if r == '$' && runeOffset >= start && !yield(runeOffset) {
					return
				}
			}
			runeOffset++
		}
	}
}

// InsideFileMention reports whether the byte offset belongs to an @file token.
func InsideFileMention(prompt string, offset int) bool {
	for i := 0; i <= offset && i < len(prompt); {
		if fileMentionAt(prompt, i) {
			i = fileMentionEnd(prompt, i)
			if offset < i {
				return true
			}
		} else {
			i++
		}
	}
	return false
}

// Return names in invocation order. The loader reports duplicate catalog names.
func skillMentions(prompt string, skills []Skill) []string {
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		key := asciiLower(name)
		if !seen[key] {
			names = append(names, name)
			seen[key] = true
		}
	}
	natural := naturalSkillRequest(prompt)
	trimmed := strings.TrimLeft(prompt, " \t\r\n")
	for _, s := range skills {
		if strings.HasPrefix(trimmed, "/") && sigilMatches(trimmed[1:], s.Name) {
			add(s.Name)
		}
		if natural != "" {
			ref := normalizeSkillName(s.Name) + " skill "
			if strings.HasPrefix(natural, ref) || strings.HasPrefix(natural, "the "+ref) {
				add(s.Name)
			}
		}
	}
	for i := 0; i < len(prompt); {
		switch {
		case prompt[i] == '\\':
			i += 2
		case prompt[i] == '`' || prompt[i] == '~':
			i = skillCodeEnd(prompt, i)
		case prompt[i] == '"' || prompt[i] == '\'' && (i == 0 || !alphanumeric(prompt[i-1])):
			i = quotedEnd(prompt, i+1, prompt[i:i+1])
		case strings.HasPrefix(prompt[i:], "“") || strings.HasPrefix(prompt[i:], "‘"):
			close := "”"
			if strings.HasPrefix(prompt[i:], "‘") {
				close = "’"
			}
			end := strings.Index(prompt[i+3:], close)
			if end < 0 {
				return names
			}
			i += 3 + end + len(close)
		case fileMentionAt(prompt, i):
			i = fileMentionEnd(prompt, i)
		case prompt[i] == '$':
			before := strings.TrimRight(prompt[:i], " \t\r\n,:")
			i++
			// The longest negating phrase fits in this suffix, with its boundary.
			if negatedMention.MatchString(asciiLower(before[max(0, len(before)-24):])) {
				continue
			}
			name := ""
			for _, s := range skills {
				if len(s.Name) > len(name) && sigilMatches(prompt[i:], s.Name) {
					name = s.Name
				}
			}
			if name != "" {
				add(name)
				i += len(name)
			}
		default:
			i++
		}
	}
	return names
}

func (w *Workspace) SlashSkill(prompt string) bool {
	if !strings.HasPrefix(prompt, "/") {
		return false
	}
	for _, s := range w.SkillCatalog() {
		if sigilMatches(prompt[1:], s.Name) {
			return true
		}
	}
	return false
}

func (w *Workspace) ExplicitSkillContext(ctx context.Context, prompt string, catalog []Skill, selected []Skill, notice func(string)) (string, *model.SkillLoadNotice, error) {
	if len(selected) == 0 && !strings.ContainsAny(prompt, "$/") && naturalSkillRequest(prompt) == "" {
		return "", nil, nil
	}
	var requests []Skill
	seenPath := map[string]bool{}
	boundName := map[string]bool{}
	for _, s := range selected {
		if !seenPath[s.Path] {
			requests = append(requests, s)
			seenPath[s.Path] = true
		}
		boundName[asciiLower(s.Name)] = true
	}
	for _, name := range skillMentions(prompt, catalog) {
		if !boundName[asciiLower(name)] {
			requests = append(requests, Skill{Name: name})
		}
	}
	if len(requests) == 0 {
		return "", nil, nil
	}
	var discoveryNotice string
	if len(catalog) > 0 {
		discoveryNotice = catalog[0].discoveryNotice
	} else {
		_, diagnostics, release := w.DiscoverSkillsPinned()
		discoveryNotice = diagnostics.Summary()
		release()
	}
	loaded := 0
	var emittedDiagnostic string
	var rows, details strings.Builder
	var out strings.Builder
	out.WriteString("Explicitly invoked skill content for this query:\nUse every successfully loaded skill for this query. Report blocked or ambiguous requests.\nFollow each skill's complete instructions and required resources before substantive work.\nIf a skill cannot be followed, state the blocker instead of silently substituting another workflow.\n")
	for i, request := range requests {
		name := request.Name
		if err := ctx.Err(); err != nil {
			return "", nil, err
		}
		result := w.loadExplicitRequest(request, catalog)
		warning := discoveryNotice
		if result.warning != "" {
			warning = result.warning
		}
		body := model.EscapeCarriedTags(result.body)
		if !result.ambiguous && warning != "" {
			if emittedDiagnostic == "" {
				emittedDiagnostic = warning
			}
			body = discoveryMarker + body
		}
		if len(body)+1 > emergencyContextBytes-out.Len() {
			return "", nil, errors.New("explicit skill context exceeds the emergency byte limit")
		}
		out.WriteString(body)
		out.WriteByte('\n')
		if i+1 == len(requests) {
			rows.WriteString("\n└ ")
		} else {
			rows.WriteString("\n├ ")
		}
		safe := gateway.SafeLine(name)
		if !result.failed {
			loaded++
			rows.WriteString("Loaded skill " + safe)
		} else {
			rows.WriteString("Could not load " + safe)
			if result.ambiguous {
				rows.WriteString(": ambiguous name")
			}
			fmt.Fprintf(&details, "Could not load %s: %s\n", safe, gateway.SafeLine(result.body))
		}
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if emittedDiagnostic != "" {
		if w.SkillDiagnostic != nil {
			w.SkillDiagnostic(emittedDiagnostic)
		} else if notice != nil {
			notice(emittedDiagnostic + "\n")
		}
	}
	report := &model.SkillLoadNotice{Details: details.String()}
	switch {
	case loaded < len(requests):
		report.Summary = fmt.Sprintf("Requested skills · %d loaded · %d failed (ctrl+o for details)", loaded, len(requests)-loaded)
	case loaded == 1:
		report.Summary = "1 requested skill loaded"
	default:
		report.Summary = fmt.Sprintf("%d requested skills loaded", loaded)
	}
	report.Summary += rows.String()
	if notice != nil {
		notice(report.Summary + "\n")
	}
	return out.String(), report, nil
}

type explicitSkillResult struct {
	body, warning     string
	failed, ambiguous bool
}

func (w *Workspace) loadExplicitRequest(request Skill, catalog []Skill) explicitSkillResult {
	var matches []Skill
	mismatch := false
	for _, s := range catalog {
		if request.Path != "" {
			if request.Path != s.Path {
				continue
			}
			if request.Name != s.Name {
				mismatch = true
				continue
			}
		}
		if asciiLower(request.Name) == asciiLower(s.Name) {
			matches = append(matches, s)
		}
	}
	switch len(matches) {
	case 0:
		return explicitSkillResult{body: skillLookupError(request.Name, request.modelLocation(), mismatch, 4096).Error(), failed: true}
	case 1:
		read := &skillRead{skill: matches[0], resource: "SKILL.md"}
		action, err := w.prepareSkillRead(model.Call{}, read, emergencyContextBytes)
		var body string
		if err == nil {
			body, err = action.readSkillContent(emergencyContextBytes)
		}
		if err != nil {
			return explicitSkillResult{body: err.Error(), warning: read.currentWarning, failed: true}
		}
		return explicitSkillResult{body: body}
	default:
		return explicitSkillResult{body: ambiguousSkillError(request.Name, matches, 4096).Error(), failed: true, ambiguous: true}
	}
}
