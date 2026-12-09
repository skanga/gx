package agent

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/workspace"
)

// fx limits each terminal-safe action field and the complete set of review rows.
const reviewFieldLimit = 64 * 1024

func reviewFieldSize(s string) int {
	n := len(s)
	if n > reviewFieldLimit {
		return n
	}
	for i, r := range s {
		switch {
		case r < 0x20 || r == 0x7f:
			n += 3 // One input byte becomes a four-byte hex escape.
		case r == utf8.RuneError:
			_, size := utf8.DecodeRuneInString(s[i:])
			if size == 1 {
				n += 3
			}
		case questionEscape(r):
			n += 8 - utf8.RuneLen(r) // These code points fit in four hex digits.
		}
	}
	return n
}

type reviewRow struct{ kind, text string }

type editEvidence struct {
	rows strings.Builder
	size int
}

// Charge the same labeled row bytes as fx. Send the reviewer the familiar
// diff prefixes, with control characters quoted so each record stays one line.
func (e *editEvidence) add(kind, value string) bool {
	e.size += len("review[]: \n") + len(kind) + reviewFieldSize(value)
	if e.size > reviewFieldLimit {
		return false
	}
	prefix := map[string]string{"addition": "+", "deletion": "-", "context": " ", "elision": "…", "notice": ""}[kind]
	e.rows.WriteString(prefix)
	for _, r := range value {
		switch {
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&e.rows, "\\x%02x", r)
		case questionEscape(r):
			fmt.Fprintf(&e.rows, "\\u{%04x}", r)
		default:
			e.rows.WriteRune(r)
		}
	}
	e.rows.WriteByte('\n')
	return true
}

func (e *editEvidence) context(lines []string, beforeChange, afterChange bool) bool {
	head, tail := 0, len(lines)
	if beforeChange {
		head = min(5, tail)
	}
	if afterChange {
		tail = max(head, tail-5)
	}
	for _, s := range lines[:head] {
		if !e.add("context", s) {
			return false
		}
	}
	if tail > head && !e.add("elision", "") {
		return false
	}
	for _, s := range lines[tail:] {
		if !e.add("context", s) {
			return false
		}
	}
	return true
}

func editLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// Exact matching for small changes. The bounded LCS table uses fx's
// addition-first tie break during reverse traversal.
func computedReviewRows(ctx context.Context, old, next []string) []reviewRow {
	stride := len(next) + 1
	table := make([]uint16, (len(old)+1)*stride)
	for i, a := range old {
		if ctx.Err() != nil {
			return nil
		}
		for j, b := range next {
			at := (i+1)*stride + j + 1
			if a == b {
				table[at] = table[at-stride-1] + 1
			} else {
				table[at] = max(table[at-1], table[at-stride])
			}
		}
	}
	var rows []reviewRow
	for i, j := len(old), len(next); i > 0 || j > 0; {
		at := i*stride + j
		switch {
		case i > 0 && j > 0 && old[i-1] == next[j-1]:
			i--
			j--
			rows = append(rows, reviewRow{"context", old[i]})
		case j > 0 && (i == 0 || table[at-1] >= table[at-stride]):
			j--
			rows = append(rows, reviewRow{"addition", next[j]})
		default:
			i--
			rows = append(rows, reviewRow{"deletion", old[i]})
		}
	}
	slices.Reverse(rows)
	return rows
}

func reviewEdit(ctx context.Context, edit model.Edit) (string, bool) {
	if ctx.Err() != nil {
		return "", false
	}
	var evidence editEvidence
	if edit.Before == edit.After {
		evidence.add("notice", "No content changes")
		return evidence.rows.String(), true
	}
	old := editLines(edit.Before)
	if ctx.Err() != nil {
		return "", false
	}
	next := editLines(edit.After)
	var beforeMarker, afterMarker string
	if len(old) > 0 && len(next) > 0 && strings.HasSuffix(edit.Before, "\n") != strings.HasSuffix(edit.After, "\n") {
		if strings.HasSuffix(edit.Before, "\n") {
			beforeMarker = "(trailing newline removed)"
		} else {
			afterMarker = "(trailing newline added)"
		}
	}
	oldCount, newCount := len(old), len(next)
	if beforeMarker != "" {
		oldCount++
	}
	if afterMarker != "" {
		newCount++
	}
	if oldCount+newCount <= 16384 && (oldCount+1)*(newCount+1) <= 1000000 {
		if beforeMarker != "" {
			old = append(old, beforeMarker)
		}
		if afterMarker != "" {
			next = append(next, afterMarker)
		}
		rows := computedReviewRows(ctx, old, next)
		if ctx.Err() != nil {
			return "", false
		}
		for i := 0; i < len(rows); {
			if ctx.Err() != nil {
				return "", false
			}
			if rows[i].kind != "context" {
				if !evidence.add(rows[i].kind, rows[i].text) {
					return "", false
				}
				i++
				continue
			}
			start := i
			var same []string
			for i < len(rows) && rows[i].kind == "context" {
				same = append(same, rows[i].text)
				i++
			}
			if !evidence.context(same, start > 0, i < len(rows)) {
				return "", false
			}
		}
	} else {
		// fx's large-file fallback retains the common ends and shows all
		// deletions and additions between them.
		prefix := 0
		for prefix < min(len(old), len(next)) && old[prefix] == next[prefix] {
			if ctx.Err() != nil {
				return "", false
			}
			prefix++
		}
		suffix := 0
		for suffix < min(len(old), len(next))-prefix && old[len(old)-1-suffix] == next[len(next)-1-suffix] {
			if ctx.Err() != nil {
				return "", false
			}
			suffix++
		}
		if !evidence.context(old[:prefix], false, true) {
			return "", false
		}
		for _, s := range old[prefix : len(old)-suffix] {
			if ctx.Err() != nil || !evidence.add("deletion", s) {
				return "", false
			}
		}
		for _, s := range next[prefix : len(next)-suffix] {
			if ctx.Err() != nil || !evidence.add("addition", s) {
				return "", false
			}
		}
		if beforeMarker != "" && !evidence.add("deletion", beforeMarker) {
			return "", false
		}
		if afterMarker != "" && !evidence.add("addition", afterMarker) {
			return "", false
		}
		if !evidence.context(next[len(next)-suffix:], true, false) {
			return "", false
		}
	}
	return evidence.rows.String(), true
}

type reviewPacket struct {
	Request          string `json:",omitempty"`
	Target           string
	PriorToolResults string
	Preimage         string `json:",omitempty"`
	TargetOS         string `json:",omitempty"`
	Executable       string `json:",omitempty"`
	SandboxPlacement string `json:",omitempty"`
	Call             model.Call
	Diff             string
	Schema           string                   `json:",omitempty"`
	Shell            *workspace.ShellRun      `json:",omitempty"`
	Receiver         *workspace.ShellReceiver `json:",omitempty"`
}

func reviewProposal(ctx context.Context, request string, action *workspace.Action, prior string) (*reviewPacket, error) {
	review := &reviewPacket{Request: request, Target: action.Target, Call: action.Call, PriorToolResults: prior}
	if reviewFieldSize(action.Target) > reviewFieldLimit || reviewFieldSize(action.Call.Name) > reviewFieldLimit {
		return nil, permissions.ErrIncompleteReview
	}
	switch {
	case action.Edit != nil:
		review.Preimage = "present"
		if action.Edit.Created {
			review.Preimage = "absent"
		}
		var complete bool
		review.Diff, complete = reviewEdit(ctx, *action.Edit)
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		if !complete {
			return nil, permissions.ErrIncompleteReview
		}
	case action.Call.Name == "shell":
		run, err := workspace.ParseShellRun(action.Call.Arguments)
		if err != nil {
			return nil, err
		}
		if run.Action == "run" {
			run.Profile, run.ShellPath = action.ShellStartup()
			review.Shell = &run
			review.TargetOS = runtime.GOOS
			review.Executable = action.CommandExecutable()
			review.SandboxPlacement = action.SandboxPlacement()
			if reviewFieldSize(review.Executable) > reviewFieldLimit {
				return nil, permissions.ErrIncompleteReview
			}
			if reviewFieldSize(run.Command) > reviewFieldLimit {
				return nil, permissions.ErrIncompleteReview
			}
		} else {
			if reviewFieldSize(action.Call.Arguments) > reviewFieldLimit {
				return nil, permissions.ErrIncompleteReview
			}
			if run.Action == "interact" && run.Chars != "" {
				review.Receiver = action.ReviewReceiver()
				if review.Receiver == nil || reviewFieldSize(review.Receiver.Cwd) > reviewFieldLimit || reviewFieldSize(review.Receiver.LaunchCommand) > reviewFieldLimit || reviewFieldSize(review.Receiver.SessionID) > reviewFieldLimit {
					return nil, permissions.ErrIncompleteReview
				}
				// Screen history is advisory. Keep the latest complete runes
				// that fit fx's smaller screen allowance.
				tail := review.Receiver.UntrustedOutputTail
				for i, size := 0, reviewFieldSize(tail); size > 2048; {
					_, n := utf8.DecodeRuneInString(tail[i:])
					size -= reviewFieldSize(tail[i : i+n])
					i += n
					review.Receiver.UntrustedOutputTail = tail[i:]
					review.Receiver.OutputOmitted = true
				}
			}
		}
	default:
		if reviewFieldSize(action.Call.Arguments) > reviewFieldLimit {
			return nil, permissions.ErrIncompleteReview
		}
		if schema, required := action.ReviewSchema(); required {
			if schema == "" || reviewFieldSize(schema) > reviewFieldLimit {
				return nil, permissions.ErrIncompleteReview
			}
			review.Schema = schema
		}
	}
	// The prepared rows or decoded command carry the action when redundant
	// wire arguments (including JSON whitespace) exceed the field limit.
	if reviewFieldSize(review.Call.Arguments) > reviewFieldLimit {
		review.Call.Arguments = ""
	}
	return review, nil
}
