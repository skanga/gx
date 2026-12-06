package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"gx/internal/gateway"
	"gx/internal/hooks"
)

func hookLogCommand(storage string, args []string, jsonMode bool, out io.Writer, usage func(string, string) error) error {
	raw := "20"
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if name != "--limit" {
			if strings.HasPrefix(name, "-") {
				return usage("InvalidHookFlag", "unknown flag "+name)
			}
			return usage("TooManyHookArgs", "got too many arguments")
		}
		if !inline {
			i++
			if i >= len(args) {
				return usage("InvalidHookFlag", "--limit needs a value")
			}
			value = args[i]
		}
		raw = value
	}
	limit, err := strconv.ParseUint(strings.ReplaceAll(strings.TrimPrefix(raw, "+"), "_", ""), 10, 64)
	if err != nil || limit == 0 || strings.HasPrefix(raw, "_") || strings.HasSuffix(raw, "_") {
		return usage("InvalidHookLimit", "--limit must be a positive whole number")
	}
	report, err := hooks.ReadLog(storage, limit)
	if err != nil {
		if !jsonMode {
			return fmt.Errorf("could not read the run log: %w", err)
		}
		code := "ReadFailed"
		if errors.Is(err, hooks.ErrLogTooLarge) {
			code = "StreamTooLong"
		}
		return errors.Join(errReported, json.NewEncoder(out).Encode(map[string]string{"kind": "hook_log", "code": code, "error": "could not read the run log: " + err.Error()}))
	}
	if jsonMode {
		return json.NewEncoder(out).Encode(report)
	}
	return writeHookLog(out, report)
}

func writeHookLog(out io.Writer, report hooks.LogSnapshot) error {
	var buf strings.Builder
	if len(report.Entries) == 0 {
		fmt.Fprintf(&buf, "No hook has run yet.\nLog: %s\n", gateway.SafeLine(report.File))
	} else {
		rows := [][6]string{{"TIME", "EVENT", "MATCH", "RAN", "DECISION", "BY"}}
		optional := func(v *string) string {
			if v == nil {
				return "-"
			}
			return gateway.SafeLine(*v)
		}
		for _, e := range report.Entries {
			t := time.UnixMilli(e.TimeMS)
			stamp := "unknown"
			if t.Year() >= 0 && t.Year() <= 9999 {
				stamp = t.Format("2006-01-02 15:04:05")
			}
			rows = append(rows, [6]string{stamp, gateway.SafeLine(e.Event), optional(e.Match), strconv.Itoa(e.Ran), gateway.SafeLine(e.Decision), optional(e.DecidedBy)})
		}
		var widths [6]int
		for _, row := range rows {
			for i, v := range row {
				widths[i] = min(128, max(widths[i], len(v)))
			}
		}
		for n, row := range rows {
			for i, v := range row {
				buf.WriteString(v)
				if i < len(row)-1 {
					buf.WriteString(strings.Repeat(" ", max(0, widths[i]-len(v))+2))
				}
			}
			buf.WriteByte('\n')
			if n > 0 {
				if reason := report.Entries[n-1].Reason; reason != nil {
					fmt.Fprintf(&buf, "  reason: %s\n", gateway.SafeLine(*reason))
				}
			}
		}
	}
	if report.Skipped > 0 {
		noun := "lines"
		if report.Skipped == 1 {
			noun = "line"
		}
		fmt.Fprintf(&buf, "%d %s could not be read.\n", report.Skipped, noun)
	}
	_, err := io.WriteString(out, buf.String())
	return err
}
