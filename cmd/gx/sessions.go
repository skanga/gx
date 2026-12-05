package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"gx/internal/session"
)

func listSessions(storage string, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "ls" {
		args = args[1:]
	}
	flags := flag.NewFlagSet("gx sessions", flag.ContinueOnError)
	flags.SetOutput(out)
	live := flags.Bool("live", false, "list currently open sessions")
	all := flags.Bool("all", false, "list sessions across workspaces in this profile")
	limit := flags.Int("limit", 100, "page size from 1 to 100")
	cursor := flags.String("cursor", "", "continue from a prior sessions result")
	asJSON := flags.Bool("json", false, "emit machine-readable JSON")
	if err := parseFlags(flags, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected sessions argument %q", flags.Arg(0))
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if *live {
		incompatible := false
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "limit" || f.Name == "cursor" {
				incompatible = true
			}
		})
		if incompatible {
			return errors.New("--live cannot be combined with --limit or --cursor")
		}
		rows, err := session.LiveSessions(storage, repositoryRoot(dir), *all)
		if err != nil {
			return err
		}
		return writeLiveSessions(out, rows, *all, *asJSON)
	}
	page, err := session.SavedPage(storage, repositoryRoot(dir), *all, *limit, *cursor)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(page)
	}
	scope := "this workspace"
	if *all {
		scope = "all workspaces"
	}
	noun := "sessions"
	if page.Count == 1 {
		noun = "session"
	}
	switch {
	case page.Count == 0 && page.Skipped > 0:
		fmt.Fprintf(out, "No readable saved sessions in %s.\n", scope)
	case page.Count == 0:
		fmt.Fprintf(out, "No saved sessions in %s.\n", scope)
	case page.More:
		fmt.Fprintf(out, "Newest %d saved %s in %s\n", page.Count, noun, scope)
	default:
		fmt.Fprintf(out, "%d saved %s in %s, newest first\n", page.Count, noun, scope)
	}
	if page.Count > 0 {
		t := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprint(t, "\nTITLE\tTURNS\tUPDATED\tSESSION ID")
		if *all {
			fmt.Fprint(t, "\tWORKSPACE")
		}
		fmt.Fprintln(t)
		for _, s := range page.Sessions {
			fmt.Fprintf(t, "%s\t%d\t%s\t%s", tableText(s.Title), s.Turns, sessionAge(time.UnixMilli(s.Updated)), s.ID)
			if *all {
				fmt.Fprintf(t, "\t%s", tableText(s.Workspace))
			}
			fmt.Fprintln(t)
		}
		if err := t.Flush(); err != nil {
			return err
		}
	}
	if page.More {
		scopeFlag := ""
		if *all {
			scopeFlag = " --all"
		}
		fmt.Fprintf(out, "\nMore  gx sessions%s --cursor %s\n", scopeFlag, page.Cursor)
	}
	if page.Skipped > 0 {
		fmt.Fprintf(out, "Skipped unreadable saved sessions: %d\n", page.Skipped)
	}
	return nil
}
func tableText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}
func sessionAge(updated time.Time) string {
	age := time.Since(updated)
	switch {
	case age < time.Minute:
		return "just now"
	case age < time.Hour:
		return fmt.Sprintf("%dm ago", age/time.Minute)
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh ago", age/time.Hour)
	case age < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", age/(24*time.Hour))
	default:
		return updated.Local().Format("2006-01-02")
	}
}

func writeLiveSessions(out io.Writer, rows []session.LiveSession, all, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(struct {
			Kind     string                `json:"kind"`
			Count    int                   `json:"count"`
			Sessions []session.LiveSession `json:"sessions"`
		}{"live_sessions", len(rows), rows})
	}
	scope := "this workspace"
	if all {
		scope = "all workspaces"
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintf(out, "No live sessions in %s.\n", scope)
		return err
	}
	counts := map[string]int{}
	models := map[string]bool{}
	for _, r := range rows {
		counts[r.State]++
		if r.Model != nil {
			models[*r.Model] = true
		} else {
			models[""] = true
		}
	}
	noun := "sessions"
	if len(rows) == 1 {
		noun = "session"
	}
	fmt.Fprintf(out, "%d live %s in %s", len(rows), noun, scope)
	for _, state := range []string{"working", "idle", "unknown"} {
		if counts[state] > 0 {
			fmt.Fprintf(out, "  ·  %d %s", counts[state], state)
		}
	}
	fmt.Fprintln(out)
	showModel := len(models) > 1
	if !showModel && rows[0].Model != nil {
		fmt.Fprintln(out, "Model", tableText(*rows[0].Model))
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].State == "working" && rows[j].State != "working" })
	t := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprint(t, "\nTITLE\tSTATUS\tUPDATED\tSESSION ID")
	if all {
		fmt.Fprint(t, "\tWORKSPACE")
	}
	if showModel {
		fmt.Fprint(t, "\tMODEL")
	}
	fmt.Fprintln(t)
	for _, r := range rows {
		fmt.Fprintf(t, "%s\t%s\t%s\t%s", tableText(r.Title), r.State, sessionAge(time.UnixMilli(r.Updated)), r.ID)
		if all {
			fmt.Fprintf(t, "\t%s", tableText(r.Workspace))
		}
		if showModel {
			model := "unknown"
			if r.Model != nil {
				model = *r.Model
			}
			fmt.Fprintf(t, "\t%s", tableText(model))
		}
		fmt.Fprintln(t)
	}
	return t.Flush()
}
