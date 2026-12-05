package session

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

type noteSources struct {
	firstTurn, lastTurn, firstTool, lastTool int
	failed                                   map[int]bool
	text, users                              []string
}

func compactionSources(state snapshot, start, end int) noteSources {
	src := noteSources{failed: map[int]bool{}}
	failed := map[string]bool{}
	questionResults := map[string]string{}
	for _, op := range state.Operations {
		unsuccessful := op.Status != "completed"
		// Toolbox dispatch records the name of the operation that actually ran.
		if !unsuccessful && op.Call.Name == "ask_user_question" {
			questionResults[op.Call.ID] = op.Result
		}
		if !unsuccessful && op.Call.Name == "shell" {
			var result struct {
				ExitCode int `json:"exit_code"`
				Signal   int
				Error    string
			}
			if json.Unmarshal([]byte(op.Result), &result) == nil {
				unsuccessful = result.ExitCode != 0 || result.Signal != 0 || result.Error != ""
			}
		}
		failed[op.Call.ID] = unsuccessful
	}
	// The initial prompt of an open turn stays live after the checkpoint.
	openUser := -1
	if end > 0 && state.Messages[end-1].Role == "tool" && (end == len(state.Messages) || state.Messages[end].Role != "user") {
		for i := end - 1; i >= 0; i-- {
			if state.Messages[i].Role == "user" {
				openUser = i
				break
			}
		}
	}
	addUser := func(text string) {
		src.users = append(src.users, normalizeWords(text))
		src.text = append(src.text, strings.ToLower(text))
	}
	turn, tool := 0, 0
	for i, m := range state.Messages {
		if m.Role == "user" {
			turn++
		}
		if i == start {
			src.firstTurn = turn
			src.firstTool = tool + 1
		}
		if i < end && i != openUser && (m.Role == "user" || m.Role == "steering") {
			addUser(m.Content)
		} else if i >= start {
			src.text = append(src.text, strings.ToLower(m.Content))
		}
		if m.Role == "tool" && i < end {
			if result, ok := questionResults[m.ToolCallID]; ok && result == m.Content {
				for _, answer := range model.DecodeQuestionAnswers(result) {
					addUser(answer.Answer)
				}
			}
		}
		for _, call := range m.Calls {
			tool++
			if i >= start {
				src.text = append(src.text, strings.ToLower(call.Arguments), strings.ToLower(call.Name))
			}
			if i >= start && i < end {
				src.failed[tool] = failed[call.ID]
			}
		}
		if i == end-1 {
			src.lastTurn = turn
			src.lastTool = tool
		}
	}
	return src
}

var turnHeading = regexp.MustCompile(`(?i)^\[?Turn (in progress|[0-9]+)\s*(?:\]|[:(–—-]|$)`)
var toolHeading = regexp.MustCompile(`^T([0-9]+)\s*(?:(?:–|—|-|to)\s*T([0-9]+)\s*)?(?:\([^)]*\)|\[[^]]*\])?\s*[:–—-]\s*(.*)$`)
var sectionStart = regexp.MustCompile(`(?i)^(Rules(?: of the session)?|Facts(?: of the session)?|Decisions|Status(?: and open)?|Open|Earlier(?: summary)?|Work summary)(:|$)`)

func splitWorkNotes(text string, src noteSources) (string, map[int]string, map[int]string) {
	works, tools := map[int]string{}, map[int]string{}
	turn := -1
	var dest map[int]string
	number, limit := 0, 0
	shared := map[int]bool{}
	var other []string
	for _, line := range strings.Split(text, "\n") {
		plain := strings.ReplaceAll(strings.TrimLeft(strings.TrimSpace(line), "#-*> \t"), "**", "")
		if match := turnHeading.FindStringSubmatch(plain); match != nil {
			turn, _ = strconv.Atoi(match[1])
			if strings.EqualFold(match[1], "in progress") {
				turn = src.lastTurn
			}
			dest = nil
			continue
		}
		if sectionStart.MatchString(plain) {
			turn = -1
			dest = nil
		}
		if turn < 0 {
			other = append(other, line)
			continue
		}
		if match := toolHeading.FindStringSubmatch(plain); match != nil {
			dest = nil
			n, e := strconv.Atoi(match[1])
			last := n
			if match[2] != "" && e == nil {
				last, e = strconv.Atoi(match[2])
			}
			if e != nil || n < src.firstTool || last < n || last > src.lastTool || tools[n] != "" {
				continue
			}
			value := strings.TrimSpace(match[3])
			if strings.EqualFold(value, "none") {
				continue
			}
			if last > n {
				value = fmt.Sprintf("T%d–T%d: %s", n, last, value)
				shared[n] = true
			}
			dest, number, limit = tools, n, 300
			dest[number] = clipNote(value, limit)
			continue
		}
		key, rest, ok := strings.Cut(plain, ":")
		if ok && (strings.EqualFold(key, "In between") || strings.EqualFold(key, "In-between")) {
			dest = nil
			if turn < src.firstTurn || turn > src.lastTurn || works[turn] != "" {
				continue
			}
			dest, number, limit = works, turn, 1200
			dest[number] = clipNote(strings.TrimSpace(rest), limit)
			continue
		}
		if plain == "" || strings.HasPrefix(plain, "Tools:") {
			dest = nil
			continue
		}
		if dest != nil {
			dest[number] = clipNote(strings.TrimSpace(dest[number]+" "+plain), limit)
		} else {
			other = append(other, line)
		}
	}
	for n, v := range works {
		if v == "" || strings.EqualFold(v, "none") {
			delete(works, n)
		} else {
			works[n] = src.checked(v, 0)
		}
	}
	for n, v := range tools {
		if v == "" {
			delete(tools, n)
			continue
		}
		call := n
		if shared[n] {
			call = 0
		}
		tools[n] = src.checked(v, call)
	}
	return strings.Join(other, "\n"), works, tools
}

func clipNote(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

var successWord = regexp.MustCompile(`(?i)\b(pass|passed|passes|passing|succeeded|success|successful|successfully|works|worked|green)\b`)
var failureWord = regexp.MustCompile(`(?i)\b(fail|failed|fails|failing|failure|error|errors|broke|broken|crash|crashed|not|no|timeout|rejected|denied|missing|exit|nonzero)\b`)
var exactSpan = regexp.MustCompile("`([^`]+)`|\"([^\"]+)\"|“([^”]+)”")
var numericValue = regexp.MustCompile(`[0-9][0-9.,]*`)
var exactWord = regexp.MustCompile(`[0-9]{3}|[0-9]\.[0-9]|^(?:/|~|\./)|://|(?:^|/)[a-zA-Z0-9_][^/]*\.[A-Za-z0-9]{2,6}(?::[0-9]+)?$`)
var recordIDs = regexp.MustCompile(`^(?:[MTLRFDSO][0-9]+(?:[-–][MTLRFDSO]?[0-9]+)?[,/]?)+$`)
var codeNames = regexp.MustCompile(`[a-zA-Z0-9_]{3,}`)

func (src noteSources) has(value string) bool {
	needle := strings.ToLower(value)
	for _, text := range src.text {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func (src noteSources) missingValues(note string) []string {
	var values []string
	add := func(v string) {
		if len(v) >= 2 && len(v) <= 200 && len(values) < 16 && !slices.Contains(values, v) {
			values = append(values, v)
		}
	}
	for _, span := range exactSpan.FindAllStringSubmatch(note, 16) {
		add(strings.Trim(span[1]+span[2]+span[3], " ,.;:!?"))
	}
	for _, word := range strings.Fields(note) {
		word = strings.Trim(word, ".,;:!?()[]{}<>\"'`*“”‘’…")
		if len(word) >= 3 && exactWord.MatchString(word) && !recordIDs.MatchString(word) {
			add(word)
		}
	}
	var missing []string
	for _, v := range values {
		if src.has(v) {
			continue
		}
		if !strings.Contains(v, " ") && strings.ContainsAny(v, "/.") {
			parts := strings.Split(v, "/")
			tail := strings.Join(parts[max(0, len(parts)-2):], "/")
			tail, _, _ = strings.Cut(tail, ":")
			if len(tail) >= 4 && src.has(tail) {
				continue
			}
		}
		numeric := strings.TrimRight(strings.ReplaceAll(numericValue.FindString(v), ",", ""), ".")
		if len(numeric) >= 3 && src.has(numeric) {
			continue
		}
		if strings.Contains(note, "`"+v+"`") {
			names := codeNames.FindAllString(v, -1)
			all := len(names) > 0
			for _, name := range names {
				if !src.has(name) {
					all = false
					break
				}
			}
			if all {
				continue
			}
		}
		missing = append(missing, v)
	}
	return missing
}

func (src noteSources) diagnostics(text string, call int) []string {
	var issues []string
	if missing := src.missingValues(text); len(missing) > 0 {
		issues = append(issues, "not in the saved turns or tool calls: "+strings.Join(missing, ", "))
	}
	if src.failed[call] && successWord.MatchString(text) && !failureWord.MatchString(text) {
		issues = append(issues, fmt.Sprintf("T%d failed", call))
	}
	return issues
}

func (src noteSources) checked(text string, call int) string {
	issues := src.diagnostics(text, call)
	for _, ref := range ledgerSources(text) {
		limit := src.lastTurn
		switch ref.kind {
		case "T":
			limit = src.lastTool
		case "L":
			continue
		}
		if issue := ref.diagnostic(limit); issue != "" {
			issues = append(issues, issue)
		}
	}

	if len(issues) > 0 {
		return text + " [check: " + strings.Join(issues, "; ") + "]"
	}
	return text
}
