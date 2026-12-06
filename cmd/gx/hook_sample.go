package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"gx/internal/gateway"
	"gx/internal/hooks"
	"gx/internal/profile"
)

func sampleHookCommand(ctx context.Context, storage string, args []string, jsonMode bool, out io.Writer, usage func(string, string) error) error {
	var event, match string
	input := "{}"
	hasMatch := false
	for i := 0; i < len(args); i++ {
		word := args[i]
		flag, value, inline := strings.Cut(word, "=")
		switch flag {
		case "--input", "--match":
			if !inline {
				i++
				if i == len(args) {
					return usage("InvalidHookFlag", flag+" needs a value")
				}
				value = args[i]
			}
			if flag == "--input" {
				input = value
			} else {
				match = value
				hasMatch = true
			}
		default:
			if strings.HasPrefix(word, "-") {
				return usage("InvalidHookFlag", "unknown flag "+word)
			}
			if event != "" {
				return usage("TooManyHookArgs", "got too many arguments")
			}
			event = word
		}
	}
	if event == "" {
		return usage("HookTestNeedsEvent", "test needs an event name, such as PreToolUse")
	}
	events := profile.HookEvents()
	if !slices.Contains(events, event) {
		return usage("UnknownHookEvent", fmt.Sprintf("gx hook test: unknown event %q. The events are: %s", event, strings.Join(events, ", ")))
	}
	depth := 0
	quoted, escaped := false, false
	for _, r := range input {
		if quoted {
			if escaped {
				escaped = false
			} else if r == '\\' {
				escaped = true
			} else if r == '"' {
				quoted = false
			}
			continue
		}
		switch r {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			if depth > 256 {
				return usage("HookInputTooDeep", "gx hook test: --input nests too deeply")
			}
		case '}', ']':
			depth--
		}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(input), &fields) != nil || fields == nil {
		return usage("InvalidHookInput", "gx hook test: --input must be a JSON object")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	inputFields := map[string]any{}
	for k, v := range fields {
		inputFields[k] = v
	}
	result, err := hooks.Dispatch(ctx, storage, cwd, hooks.Event{Name: event, Match: match, Surface: "ask", Fields: inputFields}, true)
	if err != nil {
		return err
	}
	if jsonMode {
		return json.NewEncoder(out).Encode(result)
	}
	plural := func(n int) string {
		if n == 1 {
			return "hook"
		}
		return "hooks"
	}
	if result.Ran == 0 {
		fmt.Fprintf(out, "No hook matched %s", event)
		if hasMatch {
			fmt.Fprintf(out, " for %q", match)
		}
		fmt.Fprintln(out, ".")
		if result.Refused {
			fmt.Fprintln(out, "The trust file was refused, so no hook runs.")
		}
	} else {
		fmt.Fprintf(out, "Ran %d %s for %s.\n", result.Ran, plural(result.Ran), event)
	}
	if result.Skipped > 0 {
		fmt.Fprintf(out, "Skipped %d waiting %s: gx's own agent runs only trusted hooks.\n", result.Skipped, plural(result.Skipped))
	}
	if result.Ran == 0 {
		return nil
	}
	fmt.Fprintln(out, "decision:", result.Decision)
	for _, row := range []struct {
		key   string
		value any
	}{{"reason", result.Reason}, {"decided_by", result.DecidedBy}, {"updated_input", result.UpdatedInput}, {"additional_context", result.Context}, {"continue_reason", result.Continue}, {"stop_reason", result.Stop}, {"updated_output", result.Output}} {
		var value string
		switch v := row.value.(type) {
		case *string:
			if v == nil {
				continue
			}
			value = *v
		case string:
			value = v
		case json.RawMessage:
			value = string(v)
		default:
			continue
		}
		fmt.Fprintf(out, "%s: %s\n", row.key, gateway.SafeLine(value))
	}
	if result.Retry {
		fmt.Fprintln(out, "retry: true")
	}
	for _, n := range result.Notices {
		fmt.Fprintf(out, "notice: %s from %s: %s\n", n.Kind, n.ID, gateway.SafeLine(n.Text))
	}
	return nil
}
