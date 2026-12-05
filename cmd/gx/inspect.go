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

const sessionUsage = "gx session <last|id>|--id <id> [--tail <1-1000>] [--json]\ngx session resume [last|id]\ngx session fork <last|id>|--id <id> [--json]\ngx session recover <id>|--id <id> [--json]"

type sessionTarget struct {
	id               string
	explicit, asJSON bool
	tail             int
}

func sessionCommand(storage string, args []string, out io.Writer) error {
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		_, err := fmt.Fprintln(out, sessionUsage)
		return err
	}
	forking := len(args) > 0 && args[0] == "fork"
	recovering := len(args) > 0 && args[0] == "recover"
	if forking || recovering {
		args = args[1:]
	}
	target, err := parseSessionTarget(args)
	if err == nil && (forking || recovering) && target.tail != 0 {
		err = errors.New("invalid arguments")
	}
	if err != nil {
		code := "InvalidSessionDetailArgs"
		if forking {
			code = "InvalidSessionForkArgs"
		} else if recovering {
			code = "InvalidSessionRecoveryArgs"
		}
		return sessionUsageFailure(out, target.asJSON, "session", code, sessionUsage, err)
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	repo := repositoryRoot(dir)
	if recovering {
		return recoverSession(storage, repo, target, out)
	}
	if forking {
		return forkSession(storage, repo, target, out)
	}
	return inspectSession(storage, repo, target, out)
}

func sessionUsageFailure(out io.Writer, asJSON bool, kind, code, usage string, reason error) error {
	problem := &usageError{reason.Error()}
	if !asJSON {
		if problem.Error() == "invalid arguments" {
			return &usageError{"usage: " + usage}
		}
		return problem
	}
	if e := json.NewEncoder(out).Encode(map[string]string{"kind": kind, "error": reason.Error(), "code": code}); e != nil {
		return e
	}
	return errors.Join(errReported, problem)
}

type parsedSessionArgs struct {
	values      map[string]string
	words       []string
	tail, limit int
}

// Read through the argument list after a bad flag so a later --json still
// selects the diagnostic stream. A flag value and words after -- are literal.
func sessionArgs(args []string, command string) (parsedSessionArgs, error) {
	options := parsedSessionArgs{values: make(map[string]string), limit: 100}

	var issue error
	allowed := strings.Fields(completionFlags[command])
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "--" {
			options.words = append(options.words, args[i+1:]...)
			break
		}
		if word == "-" || !strings.HasPrefix(word, "-") {
			options.words = append(options.words, word)
			continue
		}
		key, value, attached := strings.Cut(word, "=")
		if !slices.Contains(allowed, key) {
			if issue == nil {
				issue = unknownFlag(word, allowed)
			}
			continue
		}
		switch key {
		case "--id", "--tail", "--limit", "--cursor":
			if !attached {
				i++
				if i == len(args) {
					if issue == nil {
						issue = fmt.Errorf("%s needs a value", key)
					}
					break
				}
				value = args[i]
			}
		default:
			if attached {
				if issue == nil {
					issue = fmt.Errorf("%s doesn't take a value", key)
				}
				continue
			}
		}
		options.values[key] = value
		if issue == nil {
			switch key {
			case "--tail":
				options.tail, issue = sessionCount(key, value, 1000)
			case "--limit":
				options.limit, issue = sessionCount(key, value, 100)
			}
		}
	}
	return options, issue
}

func sessionCount(key, value string, max int) (int, error) {
	n, err := strconv.ParseUint(strings.ReplaceAll(value, "_", ""), 10, 16)
	if err != nil || n < 1 || n > uint64(max) || strings.HasPrefix(value, "_") || strings.HasSuffix(value, "_") {
		return 0, fmt.Errorf("%s takes a whole number from 1 to %d, not %s", key, max, tableText(value))
	}
	return int(n), nil
}

func parseSessionTarget(args []string) (sessionTarget, error) {
	options, err := sessionArgs(args, "session")
	flags, words := options.values, options.words
	var t sessionTarget
	_, t.asJSON = flags["--json"]
	if err != nil {
		return t, err
	}
	t.id, t.explicit = flags["--id"]
	if len(words) > 1 || len(words) == 1 && t.explicit {
		return t, errors.New("invalid arguments")
	}
	if len(words) == 1 {
		t.id = words[0]
	}
	t.tail = options.tail
	t.id = strings.Trim(t.id, " \t\r\n")
	if t.id == "" {
		return t, errors.New("invalid arguments")
	}
	return t, nil
}

func inspectSession(storage, repo string, target sessionTarget, out io.Writer) error {
	id := target.id
	var err error
	var summary session.Summary
	var detail session.Detail
	summaryOnly := id == "last" && !target.explicit && target.tail == 0
	if id == "last" && !target.explicit {
		summary, err = session.LatestSummary(storage, repo)
		id = summary.ID
	}
	if err == nil && !summaryOnly {
		detail, err = session.Inspect(storage, repo, id, target.tail)
	}
	if err != nil {
		return sessionLookupError(out, target.asJSON, err)
	}
	if target.asJSON {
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
	if errors.Is(err, session.ErrRecoveryBoundary) {
		code = "SessionRecoveryBoundaryInvalid"
	}
	if errors.Is(err, session.ErrUnsafeRecoveryPath) {
		code = "DurablePathUnsafe"
	}
	if !asJSON {
		return err
	}
	if err := json.NewEncoder(out).Encode(map[string]string{"kind": "session", "error": err.Error(), "code": code}); err != nil {
		return err
	}
	return errReported
}

func forkSession(storage, repo string, target sessionTarget, out io.Writer) error {
	fork := session.Fork
	if target.explicit {
		fork = session.ForkID
	}
	result, err := fork(storage, repo, target.id)
	if err != nil {
		return sessionLookupError(out, target.asJSON, err)
	}
	if target.asJSON {
		return json.NewEncoder(out).Encode(result)
	}
	_, err = fmt.Fprintf(out, "[session fork] copied %s to %s\nhistory_turns: %d\nresume: gx --resume %s\n", result.SourceID, result.ForkID, result.Turns, result.ForkID)
	return err
}

func recoverSession(storage, repo string, target sessionTarget, out io.Writer) error {
	result, err := session.Recover(storage, repo, target.id)
	if err != nil {
		return sessionLookupError(out, target.asJSON, err)
	}
	if target.asJSON {
		return json.NewEncoder(out).Encode(result)
	}
	_, err = fmt.Fprintf(out, "[session recovery] copied %s to %s\nhistory_turns: %d\nresume: gx --resume %s\n", result.SourceID, result.RecoveredID, result.Turns, result.RecoveredID)
	return err
}
