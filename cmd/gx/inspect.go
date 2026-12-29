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
	"unicode/utf8"

	"gx/internal/filelock"
	"gx/internal/session"
)

const homeMessage = "HOME is not set to an absolute path"

func homeFailure(out io.Writer, asJSON bool, kind string) error {
	message := homeMessage
	if kind == "config" {
		message = "failed to save ~/.config/gx/settings.json: HomeNotSet"
	}
	if asJSON {
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": kind, "error": message, "code": "HomeNotSet"}); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(os.Stderr, "gx %s: %s\n", kind, message)
	}
	return errReported
}

var errReported = errors.New("command failed")

type sessionTarget struct {
	id               string
	explicit, asJSON bool
	tail             int
}

func sessionCommand(storage string, args []string, out io.Writer) error {
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		_, err := fmt.Fprintln(out, sessionGuide)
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
	if storage == "" {
		return homeFailure(out, target.asJSON, "session")
	}
	if err := session.CheckStorage(storage); err != nil {
		return sessionLookupError(out, target.asJSON, "session", err)
	}
	repo, err := canonicalLaunchDirectory()
	if err != nil {
		return err
	}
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
		if reason.Error() != "invalid arguments" {
			fmt.Fprintf(os.Stderr, "gx %s: %s\n", kind, reason)
		}
		fmt.Fprintln(os.Stderr, "usage:", usage)
		return errors.Join(errReported, problem)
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
	pagingFlag  string
}

// Read through the argument list after a bad flag so a later --json still
// selects the diagnostic stream. A flag value and words after -- are literal.
func sessionArgs(args []string, command string) (parsedSessionArgs, error) {
	return parseCommandOperands(args, strings.Fields(completionFlags[command]), command == "session")
}

func parseCommandArgs(args, allowed []string) (parsedSessionArgs, error) {
	return parseCommandOperands(args, allowed, false)
}

func parseCommandOperands(args, allowed []string, dashOperands bool) (parsedSessionArgs, error) {
	options := parsedSessionArgs{values: make(map[string]string), limit: 100}

	var issue, valueError error
	badCursor := false
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "--" {
			options.words = append(options.words, args[i+1:]...)
			break
		}
		// A base64url session ID can start with a single dash. Keep
		// double-dash options subject to normal flag validation.
		if word == "-" || !strings.HasPrefix(word, "-") || dashOperands && !strings.HasPrefix(word, "--") {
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
		case "--id", "--tail", "--limit", "--cursor", "--period":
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
		if options.pagingFlag == "" && (key == "--cursor" || key == "--limit") {
			options.pagingFlag = key
		}
		if valueError == nil {
			switch key {
			case "--period":
				if value != "today" && value != "7d" && value != "month" {
					valueError = errors.New("invalid arguments")
				}
			case "--tail":
				options.tail, valueError = sessionCount(key, value, 1000)
			case "--limit":
				options.limit, valueError = sessionCount(key, value, 100)
			case "--cursor":
				if _, _, err := session.ParseCursor(value); err != nil {
					badCursor = true
				}
			}
		}
	}
	if issue != nil {
		return options, issue
	}
	if valueError != nil {
		return options, valueError
	}
	if badCursor {
		return options, errors.New("invalid arguments")
	}
	return options, nil
}

func sessionCount(key, value string, max int) (int, error) {
	n, err := strconv.ParseUint(strings.ReplaceAll(value, "_", ""), 10, 16)
	if err != nil || n < 1 || n > uint64(max) || strings.HasPrefix(value, "_") || strings.HasSuffix(value, "_") {
		return 0, fmt.Errorf("%s takes a whole number from 1 to %d, not %s", key, max, transcriptLabel(value))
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
		var unsafe *session.LegacyWriteError
		if errors.As(err, &unsafe) {
			err = fmt.Errorf("session %s can't be read safely: %w", id, unsafe)
		}
	}
	if err != nil {
		return sessionLookupError(out, target.asJSON, "session", err)
	}
	if target.asJSON {
		if summaryOnly {
			return json.NewEncoder(out).Encode(summary.JSONFields("session_summary"))
		}
		return json.NewEncoder(out).Encode(detail)
	}
	if summaryOnly {
		detail = session.Detail{ID: id, Created: summary.Created, Updated: summary.Updated, Language: summary.Language, Total: summary.Turns}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[session] %s\n", transcriptLabel(detail.ID))
	if detail.Address != "" {
		fmt.Fprintf(&b, "address: %s\n", transcriptLabel(detail.Address))
	}
	fmt.Fprintf(&b, "created_at_ms: %d\nupdated_at_ms: %d\nlanguage: %s\nhistory_len: %d\n", detail.Created, detail.Updated, transcriptLabel(detail.Language), detail.Total)
	if detail.First > 0 {
		fmt.Fprintf(&b, "first_turn: %d\n", detail.First)
	}
	if !summaryOnly && detail.Total == 0 {
		b.WriteString("\n(no history yet)\n")
	}
	for i, t := range detail.History {
		fmt.Fprintf(&b, "\n[turn %d]\n", max(1, detail.First)+i)
		if t.CompactedSummary != nil {
			fmt.Fprintf(&b, "[compacted] removed_turns=%d compactions=%d\n%s\n", t.Removed, t.Compactions, transcriptText(t.CompactedSummary.Text()))
			continue
		}
		fmt.Fprintf(&b, "[user]\n%s\n", transcriptText(t.User.Text))
		if len(t.User.Images) > 0 {
			fmt.Fprintf(&b, "[images] %d\n", len(t.User.Images))
		}
		for _, im := range t.User.Images {
			fmt.Fprintf(&b, " - %s (%s)\n", transcriptLabel(im.Path), transcriptLabel(im.MediaType))
		}
		if e := t.Execution; e != nil && !e.IsEmpty() {
			b.WriteString("[execution]\n")
			for _, step := range e.Steps {
				if step.Assistant != nil {
					fmt.Fprintf(&b, "assistant:\n%s\n", transcriptText(*step.Assistant))
				}
				for _, c := range step.Calls {
					fmt.Fprintf(&b, "tool_call: %s %s\narguments:\n%s\n", transcriptLabel(c.ID), transcriptLabel(c.Name), transcriptText(c.Arguments))
				}
				for _, r := range step.Results {
					fmt.Fprintf(&b, "tool_result: %s %s %s\noutput:\n%s\n", transcriptLabel(r.ID), transcriptLabel(r.Name), transcriptLabel(r.Status), transcriptText(r.Output))
				}
			}
			for _, file := range e.Files {
				fmt.Fprintf(&b, "file: %s %s %s\n", transcriptLabel(file.Action), transcriptLabel(file.Status), transcriptLabel(file.Path))
			}
		}
		if t.Assistant != nil {
			fmt.Fprintf(&b, "[assistant]\n%s\n", transcriptText(*t.Assistant))
		}
		if t.InterruptedTools != nil {
			b.WriteString("[interrupted]\n")
			if t.Call == nil {
				b.WriteString("tool: (none)\n")
			} else {
				fmt.Fprintf(&b, "tool_call_id: %s\ntool_name: %s\n", transcriptLabel(t.Call.ID), transcriptLabel(t.Call.Name))
			}
			if len(t.Completed) > 0 {
				fmt.Fprintf(&b, "completed_tools: %s\n", transcriptLabel(strings.Join(t.Completed, ", ")))
			}
		}
	}
	_, err = io.WriteString(out, b.String())
	return err
}

func transcriptLabel(s string) string { return escapeTranscript(s, false) }

func transcriptText(s string) string {
	if s == "" {
		return "(empty)"
	}
	// The caller terminates the block with one newline.
	return strings.TrimSuffix(escapeTranscript(s, true), "\n")
}

func escapeTranscript(s string, multiline bool) string {
	return escapeDisplayText(s, multiline, 0)
}

// A positive limit reserves space for an ellipsis when clipping. Keep UTF-8
// characters and terminal escape labels whole at the boundary.
func escapeDisplayText(s string, multiline bool, limit int) string {
	var b strings.Builder
	boundary := 0
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case multiline && strings.HasPrefix(s, "\r\n"):
			b.WriteByte('\n')
			size = 2
		case multiline && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case r == utf8.RuneError && size == 1 || r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", s[0])
		case r >= 0x80 && r <= 0x9f || !multiline && ((r >= 0x200b && r <= 0x200f) || (r >= 0x2028 && r <= 0x202e) || (r >= 0x2060 && r <= 0x206f) || r == 0xfeff):
			fmt.Fprintf(&b, "\\u{%04x}", r)
		default:
			b.WriteString(s[:size])
		}
		if limit > 0 {
			if b.Len() > limit {
				return b.String()[:boundary] + "..."[:min(3, limit)]
			}
			if b.Len() <= limit-3 {
				boundary = b.Len()
			}
		}
		s = s[size:]
	}
	return b.String()
}

func sessionLookupError(out io.Writer, asJSON bool, kind string, err error) error {
	code := "InvalidSessionFormat"
	var addressErr *session.AgentAddressError
	if errors.As(err, &addressErr) {
		code = addressErr.Code
	}
	if errors.Is(err, session.ErrInvalidSessionID) {
		code = "InvalidSessionId"
	}
	if errors.Is(err, os.ErrNotExist) {
		code = "SessionNotFound"
		err = errors.New("record not found")
	}
	if errors.Is(err, session.ErrNoSavedSessions) {
		code = "NoSavedSessions"
	}
	if errors.Is(err, session.ErrNoReadableSessions) {
		code = "NoReadableSessions"
	}
	if errors.Is(err, session.ErrRecoveryNotNeeded) {
		code = "SessionRecoveryNotNeeded"
	}
	if errors.Is(err, filelock.ErrBusy) {
		code = "SessionBusy"
		err = errors.New("session is busy or the filesystem cannot provide the required lock")
	}
	if errors.Is(err, session.ErrRecoveryBoundary) {
		code = "SessionRecoveryBoundaryInvalid"
	}
	if errors.Is(err, session.ErrUnsafeRecoveryPath) {
		code = "DurablePathUnsafe"
	}
	var corruptJournal *session.CorruptFXJournal
	var legacyRead *session.LegacyReadError
	if errors.Is(err, session.ErrInvalidSessionFormat) && !errors.As(err, &corruptJournal) && !errors.As(err, &legacyRead) {
		err = session.ErrInvalidSessionFormat
	}
	if errors.Is(err, session.ErrUnsupportedVersion) {
		code = "UnsupportedSessionSchema"
	}
	message := transcriptLabel(err.Error())
	if !asJSON {
		fmt.Fprintln(os.Stderr, "gx session:", message)
		return errReported
	}
	if err := json.NewEncoder(out).Encode(map[string]string{"kind": kind, "error": message, "code": code}); err != nil {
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
		return sessionLookupError(out, target.asJSON, "session", err)
	}
	if target.asJSON {
		return json.NewEncoder(out).Encode(result)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[session fork] copied %s to %s\nhistory_turns: %d\n", result.SourceID, result.ForkID, result.Turns)
	if result.CopiedAgents > 0 {
		fmt.Fprintf(&b, "copied_agents: %d\n", result.CopiedAgents)
	}
	if !result.FilesComplete {
		b.WriteString("warning: some side files could not be copied\n")
	}
	fmt.Fprintf(&b, "resume: gx --resume %s\n", result.ForkID)
	_, err = io.WriteString(out, b.String())
	return err
}

func recoverSession(storage, repo string, target sessionTarget, out io.Writer) error {
	result, err := session.Recover(storage, repo, target.id)
	var unsafe *session.LegacyWriteError
	if errors.As(err, &unsafe) {
		err = fmt.Errorf("session %s can't be recovered safely: %w", target.id, unsafe)
	}
	if err != nil {
		return sessionLookupError(out, target.asJSON, "session", err)
	}
	partial := result.Status == session.RecoveryWithUnverifiedArtifacts
	if target.asJSON {
		err = json.NewEncoder(out).Encode(result)
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "[session recovery] copied %s to %s\nhistory_turns: %d\n", result.SourceID, result.RecoveredID, result.Turns)
		if partial {
			b.WriteString("warning: legacy command artifacts could not be authenticated\n")
		}
		if result.PermissionRulesDropped {
			b.WriteString("warning: saved permission rules could not be read and were not copied\n")
		}
		fmt.Fprintf(&b, "resume: gx --resume %s\n", result.RecoveredID)
		_, err = io.WriteString(out, b.String())
	}
	if err == nil && partial {
		return errReported
	}
	return err
}
