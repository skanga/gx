package workspace

import (
	"fmt"
	"strings"
)

const editNotFound = "edit_file failed: old_string not found in file. Re-read the file to see its current contents; if the change is already applied, do not retry this edit."

// EditMatchFailure reports a failed edit without disclosing the current file.
// WithLines adds bounded excerpts when the caller has checked read permission.
type EditMatchFailure struct {
	InWorkspace  bool
	Path, Target string
	content, old string
	count        int
	identical    bool
}

func (e *EditMatchFailure) Error() string {
	if e.identical {
		return "edit_file failed: old_string and new_string are identical"
	}
	if e.count == 0 {
		return editNotFound
	}
	return fmt.Sprintf("edit_file failed: old_string is not unique (found %d occurrences), provide more context", e.count)
}

func (e *EditMatchFailure) WithLines() string {
	if e.identical || e.old == "" {
		return e.Error()
	}
	if e.count == 0 {
		return closestEditHint(e.content, e.old)
	}
	var numbers []string
	var snippets strings.Builder
	line, previous, endShown := 1, 0, -1
	shown, remaining := 0, 2048
	lastLine := 0
	for search := 0; search < len(e.content); {
		offset := strings.Index(e.content[search:], e.old)
		if offset < 0 {
			break
		}
		pos := search + offset
		search = pos + len(e.old)
		line += strings.Count(e.content[previous:pos], "\n")
		previous = pos
		if line != lastLine {
			if len(numbers) == 5 {
				numbers = append(numbers, "...")
				break
			}
			numbers = append(numbers, fmt.Sprint(line))
			lastLine = line
		}
		if pos < endShown || shown == 3 {
			continue
		}
		begin := pos
		startLine := line
		for n := 0; n < 3; n++ {
			begin = strings.LastIndexByte(e.content[:begin], '\n') + 1
			if begin <= endShown+1 || begin == 0 || n == 2 {
				break
			}
			begin--
			startLine--
		}
		begin = min(pos, max(begin, endShown+1))
		end := search - 1
		if e.content[end] != '\n' {
			n := strings.IndexByte(e.content[search:], '\n')
			end = len(e.content)
			if n >= 0 {
				end = search + n
			}
		}
		quote := strings.TrimSuffix(e.content[begin:end], "\r")
		if len(quote) > remaining {
			shown = 3
			continue
		}
		endLine := startLine + strings.Count(quote, "\n")
		if startLine == endLine {
			fmt.Fprintf(&snippets, "\nLine %d reads:\n", startLine)
		} else {
			fmt.Fprintf(&snippets, "\nLines %d-%d read:\n", startLine, endLine)
		}
		snippets.WriteString(quote)
		remaining -= len(quote)
		shown++
		endShown = end
	}
	label := "lines"
	if len(numbers) == 1 {
		label = "line"
	}
	return fmt.Sprintf("edit_file failed: old_string is not unique (found %d occurrences, on %s %s), provide more context%s", e.count, label, strings.Join(numbers, ", "), snippets.String())
}

// closestEditHint aligns the requested lines with the current file. An exact
// line of at least four bytes votes for its matching window. If no line votes,
// a shared prefix or suffix of the longest requested line can place the edit.
func closestEditHint(content, old string) string {
	file := strings.TrimSuffix(content, "\n")
	if strings.Count(file, "\n") >= 100000 {
		return editNotFound
	}
	lines := strings.Split(file, "\n")
	request := strings.SplitN(strings.TrimRight(old, "\n"), "\n", 257)
	request = request[:min(256, len(request))]
	anchors := make(map[string][]int)
	longest := 0
	for i, text := range request {
		request[i] = strings.Trim(text, " \t\r")
		if len(request[i]) > len(request[longest]) {
			longest = i
		}
		if len(request[i]) >= 4 {
			anchors[request[i]] = append(anchors[request[i]], i)
		}
	}
	votes := make([]int, len(lines)+len(request))
	best, score := 0, 0
	for i, text := range lines {
		for _, offset := range anchors[strings.Trim(text, " \t\r")] {
			slot := i + len(request) - 1 - offset
			votes[slot]++
			if votes[slot] > score {
				best, score = max(0, i-offset), votes[slot]
			}
		}
	}
	if score == 0 {
		anchor := request[longest]
		if len(anchor) < 8 {
			return editNotFound
		}
		for i, text := range lines {
			text = strings.Trim(text, " \t\r")
			limit := min(len(anchor), len(text))
			prefix, suffix := 0, 0
			for prefix < limit && anchor[prefix] == text[prefix] {
				prefix++
			}
			for suffix < limit && anchor[len(anchor)-1-suffix] == text[len(text)-1-suffix] {
				suffix++
			}
			if shared := max(prefix, suffix); shared > score {
				best, score = max(0, i-longest), shared
			}
		}
		if score < 8 || score*2 < len(anchor) {
			return editNotFound
		}
	}
	// Keep internal CRLF pairs and omit the last quoted line's terminator.
	last := best
	size := len(strings.TrimSuffix(lines[best], "\r"))
	if size > 4096 {
		return editNotFound
	}
	for i := best + 1; i < min(len(lines), best+min(40, len(request))); i++ {
		size += len(lines[i-1]) - len(strings.TrimSuffix(lines[i-1], "\r")) + 1 + len(strings.TrimSuffix(lines[i], "\r"))
		if size > 4096 {
			break
		}
		last = i
	}
	where := fmt.Sprintf("line %d.\nIt currently reads:", best+1)
	if last != best {
		where = fmt.Sprintf("lines %d-%d.\nThey currently read:", best+1, last+1)
	}
	return "edit_file failed: old_string not found in file; the closest match is " + where + "\n" + strings.TrimSuffix(strings.Join(lines[best:last+1], "\n"), "\r") + "\nIf the change is already applied, do not retry this edit."
}
