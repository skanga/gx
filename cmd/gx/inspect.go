package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"gx/internal/session"
)

var errReported = errors.New("command failed")

func inspectSession(storage string, args []string, out io.Writer) error {
	var id string
	var explicit, asJSON bool
	var tail int
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			_, err := fmt.Fprintln(out, "gx session <last|id> [--tail <1-1000>] [--json]\ngx session --id <id> [--tail <1-1000>] [--json]\ngx session resume [last|id]\ngx session fork <last|id>|--id <id> [--json]")
			return err
		case "--json":
			asJSON = true
		case "--tail":
			if i+1 >= len(args) || tail != 0 {
				return errors.New("expected one --tail count")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 1000 {
				return errors.New("--tail takes a whole number from 1 to 1000")
			}
			tail = n
		case "--id":
			if id != "" || i+1 >= len(args) {
				return errors.New("expected one session ID")
			}
			i++
			id = args[i]
			explicit = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return unknownFlag(args[i], strings.Fields(completionFlags["session"]))
			}
			if id != "" {
				return fmt.Errorf("unexpected session argument %q", args[i])
			}
			id = args[i]
		}
	}
	if id == "" {
		return errors.New("usage: gx session <last|id> [--tail <1-1000>] [--json]")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	repo := repositoryRoot(dir)
	var summary session.Summary
	var detail session.Detail
	summaryOnly := id == "last" && !explicit && tail == 0
	if id == "last" && !explicit {
		summary, err = session.LatestSummary(storage, repo)
		id = summary.ID
	}
	if err == nil && !summaryOnly {
		detail, err = session.Inspect(storage, repo, id, tail)
	}
	if err != nil {
		return sessionLookupError(out, asJSON, err)
	}
	if asJSON {
		if summaryOnly {
			return json.NewEncoder(out).Encode(struct {
				Kind string `json:"kind"`
				session.Summary
			}{"session_summary", summary})
		}
		return json.NewEncoder(out).Encode(detail)
	}
	if summaryOnly {
		detail = session.Detail{ID: id, Created: summary.Created, Updated: summary.Updated, Language: summary.Language, Total: summary.Turns}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[session] %s\ncreated_at_ms: %d\nupdated_at_ms: %d\nlanguage: %s\nhistory_len: %d\n", detail.ID, detail.Created, detail.Updated, detail.Language, detail.Total)
	if detail.First > 0 {
		fmt.Fprintf(&b, "first_turn: %d\n", detail.First)
	}
	if !summaryOnly && detail.Total == 0 {
		b.WriteString("\n(no history yet)\n")
	}
	for i, t := range detail.History {
		fmt.Fprintf(&b, "\n[turn %d]\n[user]\n%s\n", max(1, detail.First)+i, transcriptText(t.User.Text))
		if len(t.User.Images) > 0 {
			fmt.Fprintf(&b, "[images] %d\n", len(t.User.Images))
		}
		for _, im := range t.User.Images {
			fmt.Fprintf(&b, " - %s (%s)\n", tableText(im.Path), tableText(im.MediaType))
		}
		if len(t.Execution.Steps) > 0 {
			b.WriteString("[execution]\n")
		}
		for _, step := range t.Execution.Steps {
			if step.Assistant != "" {
				fmt.Fprintf(&b, "assistant:\n%s\n", transcriptText(step.Assistant))
			}
			for _, c := range step.Calls {
				fmt.Fprintf(&b, "tool_call: %s %s\narguments:\n%s\n", tableText(c.ID), tableText(c.Name), transcriptText(c.Arguments))
			}
			for _, r := range step.Results {
				fmt.Fprintf(&b, "tool_result: %s %s %s\noutput:\n%s\n", tableText(r.ID), tableText(r.Name), tableText(r.Status), transcriptText(r.Output))
			}
		}
		if t.Kind == "interrupted" {
			b.WriteString("[interrupted]\n")
		} else {
			fmt.Fprintf(&b, "[assistant]\n%s\n", transcriptText(t.Assistant))
		}
	}
	_, err = io.WriteString(out, b.String())
	return err
}

func transcriptText(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = tableText(lines[i])
	}
	return strings.Join(lines, "\n")
}

func sessionLookupError(out io.Writer, asJSON bool, err error) error {
	code := "InvalidSessionFormat"
	if errors.Is(err, os.ErrNotExist) {
		code = "SessionNotFound"
		err = errors.New("record not found")
	}
	if errors.Is(err, session.ErrNoSavedSessions) {
		code = "NoSavedSessions"
	}
	if !asJSON {
		return err
	}
	if err := json.NewEncoder(out).Encode(map[string]string{"kind": "session", "error": err.Error(), "code": code}); err != nil {
		return err
	}
	return errReported
}

func forkSession(storage string, args []string, out io.Writer) error {
	const usage = "gx session fork <last|id>|--id <id> [--json]"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	var target string
	var explicit, positional, asJSON bool
	invalid := func(reason string) error {
		problem := &usageError{"usage: " + usage}
		if !slices.Contains(args, "--json") {
			if reason != "invalid arguments" {
				return &usageError{reason}
			}
			return problem
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": "session", "error": reason, "code": "InvalidSessionForkArgs"}); err != nil {
			return err
		}
		return errors.Join(errReported, problem)
	}
	for i := 0; i < len(args); i++ {
		word := args[i]
		switch {
		case word == "--json":
			asJSON = true
		case word == "--id" || strings.HasPrefix(word, "--id="):
			explicit = true
			if word == "--id" {
				i++
				if i == len(args) {
					return invalid("invalid arguments")
				}
				target = args[i]
			} else {
				target = strings.TrimPrefix(word, "--id=")
			}
		case strings.HasPrefix(word, "-"):
			if word == "--tail" || strings.HasPrefix(word, "--tail=") {
				return invalid("invalid arguments")
			}
			return invalid(unknownFlag(word, strings.Fields(completionFlags["session fork"])).Error())
		default:
			if positional {
				return invalid("invalid arguments")
			}
			positional = true
			target = word
		}
	}
	target = strings.Trim(target, " \t\r\n")
	if target == "" || positional && explicit {
		return invalid("invalid arguments")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	fork := session.Fork
	if explicit {
		fork = session.ForkID
	}
	result, err := fork(storage, repositoryRoot(dir), target)
	if err != nil {
		return sessionLookupError(out, asJSON, err)
	}
	if asJSON {
		return json.NewEncoder(out).Encode(result)
	}
	_, err = fmt.Fprintf(out, "[session fork] copied %s to %s\nhistory_turns: %d\nresume: gx --resume %s\n", result.SourceID, result.ForkID, result.Turns, result.ForkID)
	return err
}
