package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/term"

	"gx/internal/displaywidth"
	"gx/internal/localtime"
	"gx/internal/session"
)

func listSessions(storage string, args []string, out io.Writer) error {
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		_, err := fmt.Fprintln(out, sessionsGuide)
		return err
	}
	if len(args) > 0 && args[0] == "convert" {
		return convertSessions(storage, args[1:], out)
	}
	if len(args) > 0 && args[0] == "ls" {
		args = args[1:]
	}
	options, err := sessionArgs(args, "sessions")
	_, asJSON := options.values["--json"]
	_, all := options.values["--all"]
	_, live := options.values["--live"]
	cursor := options.values["--cursor"]
	if err == nil && len(options.words) > 0 {
		err = errors.New("invalid arguments")
	}
	if err == nil && live && options.pagingFlag != "" {
		err = fmt.Errorf("--live lists every live session, so it takes no %s", options.pagingFlag)
	}
	if err != nil {
		return sessionUsageFailure(out, asJSON, "sessions", "InvalidLocalSurfaceArgs", sessionsUsage, err)
	}
	if storage == "" {
		return homeFailure(out, asJSON, "sessions")
	}
	dir, err := canonicalLaunchDirectory()
	if err != nil {
		return err
	}
	if live {
		rows, err := session.LiveSessions(storage, dir, all)
		if err != nil {
			return sessionLookupError(out, asJSON, "sessions", err)
		}
		return writeLiveSessions(out, rows, all, asJSON)
	}
	page, err := session.SavedPage(storage, dir, all, options.limit, cursor)
	if err != nil {
		return sessionLookupError(out, asJSON, "sessions", err)
	}
	if asJSON {
		return json.NewEncoder(out).Encode(page)
	}
	return writeSavedSessions(out, page, all)
}

type sessionListStyle struct {
	width int
	color bool
	home  string
}

func listStyle(out io.Writer) sessionListStyle {
	var style sessionListStyle
	style.home, _ = os.UserHomeDir()
	if f, ok := out.(*os.File); ok && term.IsTerminal(f.Fd()) {
		style.color = os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
		if style.color {
			style.width, _, _ = term.GetSize(f.Fd())
		}
	}
	return style
}

func (s sessionListStyle) paint(text, code string) string {
	if s.color && code != "" {
		return "\x1b[" + code + "m" + text + "\x1b[0m"
	}
	return text
}

func (s sessionListStyle) workspace(path string) string {
	if s.home != "" && path != "" {
		if rel, err := filepath.Rel(s.home, path); err == nil {
			if rel == "." {
				return "~"
			}
			if filepath.IsLocal(rel) {
				path = filepath.Join("~", rel)
			}
		}
	}
	return transcriptLabel(path)
}

func pluralSessions(count int) string {
	if count == 1 {
		return "session"
	}
	return "sessions"
}

func (s sessionListStyle) hint(out *strings.Builder, label, command string) {
	fmt.Fprintln(out, s.paint(fmt.Sprintf("%-18s%s", label, command), "2"))
}

func writeSavedSessions(w io.Writer, page session.Page, all bool) error {
	style := listStyle(w)
	var out strings.Builder
	scope := "this workspace"
	if all {
		scope = "all workspaces"
	}
	if page.Count == 0 {
		prefix := ""
		if page.Skipped > 0 {
			prefix = "readable "
		}
		fmt.Fprintf(&out, "No %ssaved sessions in %s.\n", prefix, scope)
	} else {
		head := fmt.Sprintf("%d saved %s in %s", page.Count, pluralSessions(page.Count), scope)
		if page.More {
			head = style.paint("Newest "+head, "1")
		} else {
			head = style.paint(head, "1") + style.paint(", newest first", "2")
		}
		fmt.Fprintf(&out, "%s\n\n", head)
		cols := []string{"TITLE", "TURNS", "UPDATED", "SESSION ID"}
		if all {
			cols = append(cols, "WORKSPACE")
		}
		var rows []sessionTableRow
		for _, r := range page.Sessions {
			row := []string{transcriptLabel(r.Title), strconv.Itoa(r.Turns), sessionAge(time.UnixMilli(r.Updated)), transcriptLabel(r.ID)}
			if all {
				row = append(row, style.workspace(r.Workspace))
			}
			rows = append(rows, sessionTableRow{cells: row})
		}
		style.table(&out, cols, rows)
		out.WriteByte('\n')
		if page.More {
			flags := ""
			if all {
				flags = "--all "
			}
			style.hint(&out, "More", "gx sessions "+flags+"--cursor "+page.Cursor)
		}
		style.hint(&out, "Read a session", "gx session <session id> --tail 5")
		style.hint(&out, "Running now", "gx sessions --live")
	}
	if page.Skipped > 0 {
		fmt.Fprintln(&out, style.paint(fmt.Sprintf("Skipped %d unreadable saved %s; run `gx doctor` for recovery guidance", page.Skipped, pluralSessions(page.Skipped)), "33"))
	}
	_, err := io.WriteString(w, out.String())
	return err
}

func stateColor(state string) string {
	switch state {
	case "working":
		return "32"
	case "unknown":
		return "33"
	}
	return "2"
}

func fitSessionTitle(text string, width int) string {
	if displaywidth.Width(text) <= width {
		return text
	}
	return displaywidth.Prefix(text, width-1) + "…"
}

type sessionTableRow struct {
	cells []string
	tree  string
}

func (s sessionListStyle) table(out *strings.Builder, columns []string, rows []sessionTableRow) {
	widths := make([]int, len(columns))
	all := append([]sessionTableRow{{cells: columns}}, rows...)
	for _, row := range all {
		for i, v := range row.cells {
			w := displaywidth.Width(v)
			if i == 0 {
				w += displaywidth.Width(row.tree)
			}
			widths[i] = max(widths[i], w)
		}
	}
	if s.width > 0 {
		room := s.width
		for _, width := range widths[1:] {
			room -= width + 2
		}
		widths[0] = min(widths[0], max(20, room))
	}
	for n, row := range all {
		if len(row.cells) == 0 {
			out.WriteByte('\n')
			continue
		}
		last := len(row.cells) - 1
		for last > 0 && row.cells[last] == "" {
			last--
		}
		for i, v := range row.cells[:last+1] {
			if i > 0 {
				out.WriteString("  ")
			}
			room := widths[i]
			if i == 0 {
				out.WriteString(s.paint(row.tree, "2"))
				room -= displaywidth.Width(row.tree)
				v = fitSessionTitle(v, room)
			}
			pad := strings.Repeat(" ", max(0, room-displaywidth.Width(v)))
			right := columns[i] == "TURNS"
			if right {
				out.WriteString(pad)
			}
			code := ""
			switch {
			case i == 0 && row.tree != "" && row.cells[1] != "working":
				code = "2"
			case n == 0 || columns[i] == "UPDATED" || columns[i] == "WORKSPACE" || columns[i] == "MODEL":
				code = "2"
			case columns[i] == "STATUS":
				code = stateColor(v)
			}
			out.WriteString(s.paint(v, code))
			if !right && i != last {
				out.WriteString(pad)
			}
		}
		out.WriteByte('\n')
	}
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
		return localtime.Format(updated.UnixMilli(), time.DateOnly)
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
	style := listStyle(out)
	if len(rows) == 0 {
		text := "No live sessions in this workspace."
		if all {
			text = "No live sessions."
		}
		_, err := fmt.Fprintln(out, text)
		return err
	}
	rank := map[string]int{"working": 0, "unknown": 1, "idle": 2}
	rows = slices.Clone(rows)
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.State != b.State {
			return rank[a.State] < rank[b.State]
		}
		return a.Updated > b.Updated
	})
	counts, models := map[string]int{}, map[string]int{}
	for _, r := range rows {
		counts[r.State]++
		if r.Model != nil {
			models[*r.Model]++
		}
	}
	common := ""
	for _, r := range rows {
		if r.Model != nil && models[*r.Model] > models[common] {
			common = *r.Model
		}
	}
	var buf strings.Builder
	head := fmt.Sprintf("%d live %s", len(rows), pluralSessions(len(rows)))
	if all {
		head += " in all workspaces"
	}
	buf.WriteString(style.paint(head, "1"))
	for _, state := range []string{"working", "idle", "unknown"} {
		if n := counts[state]; n > 0 {
			buf.WriteString("  ·  " + style.paint(fmt.Sprintf("%d %s", n, state), stateColor(state)))
		}
	}
	buf.WriteByte('\n')
	if common != "" {
		line := "Model " + transcriptLabel(common)
		if len(models) > 1 {
			line += ", unless the MODEL column names another"
		}
		fmt.Fprintln(&buf, style.paint(line, "2"))
	}
	buf.WriteByte('\n')
	cols := []string{"TITLE", "STATUS", "UPDATED", "SESSION ID"}
	if all {
		cols = append(cols, "WORKSPACE")
	}
	if len(models) > 1 {
		cols = append(cols, "MODEL")
	}
	var cells []sessionTableRow
	for i, r := range rows {
		if i > 0 && rows[i-1].State == "working" && r.State != "working" {
			cells = append(cells, sessionTableRow{})
		}
		row := []string{transcriptLabel(r.Title), transcriptLabel(r.State), sessionAge(time.UnixMilli(r.Updated)), transcriptLabel(r.ID)}
		if all {
			row = append(row, style.workspace(r.Workspace))
		}
		if len(models) > 1 && r.Model != nil && *r.Model != common {
			row = append(row, transcriptLabel(*r.Model))
		}
		cells = append(cells, sessionTableRow{cells: row})
		cells = appendLiveAgents(cells, r.Agents, "")
	}
	style.table(&buf, cols, cells)
	buf.WriteByte('\n')
	style.hint(&buf, "Read a session", "gx session <session id> --tail 5")
	style.hint(&buf, "Read a subagent", "gx session <session id>/<name> --tail 5")
	flags := ""
	if all {
		flags = " --all"
	}
	style.hint(&buf, "Every field", "gx sessions --live"+flags+" --json")
	_, err := io.WriteString(out, buf.String())
	return err
}

func appendLiveAgents(rows []sessionTableRow, agents []session.LiveAgent, indent string) []sessionTableRow {
	for i, agent := range agents {
		branch, nested := "├─ ", "│  "
		if i == len(agents)-1 {
			branch, nested = "└─ ", "   "
		}
		rows = append(rows, sessionTableRow{tree: indent + branch, cells: []string{transcriptLabel(agent.Name), transcriptLabel(agent.State)}})
		rows = appendLiveAgents(rows, agent.Agents, indent+nested)
	}
	return rows
}

// These three controls are otherwise preserved in multiline transcript text.
var reportBreaks = strings.NewReplacer("\r", `\x0d`, "\n", `\x0a`, "\t", `\x09`)

func conversionLine(s string) string {
	return escapeTranscript(reportBreaks.Replace(s), true)
}

func convertSessions(storage string, args []string, out io.Writer) error {
	options, err := sessionArgs(args, "sessions")
	_, asJSON := options.values["--json"]
	_, all := options.values["--all"]
	_, live := options.values["--live"]
	if err == nil && (len(options.words) > 0 || all || live || options.pagingFlag != "") {
		err = errors.New("invalid arguments")
	}
	if err != nil {
		return sessionUsageFailure(out, asJSON, "sessions", "InvalidLocalSurfaceArgs", sessionsUsage, err)
	}
	if storage == "" {
		return homeFailure(out, asJSON, "sessions")
	}
	report, err := session.ConvertLegacySessions(storage)
	if err != nil {
		return sessionLookupError(out, asJSON, "sessions", err)
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(report)
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "converted %d, busy %d, unreadable %d\n", report.Converted, report.Busy, report.Unreadable)
		for _, issue := range report.Skipped {
			if issue.Error == "SessionBusy" {
				fmt.Fprintf(&b, "%s: busy, open in another fx or gx process\n", conversionLine(issue.ID))
			} else {
				fmt.Fprintf(&b, "%s: unreadable: %s\n", conversionLine(issue.ID), conversionLine(issue.Reason))
			}
		}
		for _, file := range report.LeftOut {
			fmt.Fprintf(&b, "%s: converted without %s", conversionLine(file.ID), conversionLine(file.File))
			if file.Member != file.ID {
				fmt.Fprintf(&b, " of its subagent %s", conversionLine(file.Member))
			}
			fmt.Fprintf(&b, " because %s; %s keeps it\n", conversionLine(file.Reason), conversionLine(filepath.Join(report.SessionDirectory, file.Member)))
		}
		for _, kept := range report.Kept {
			fmt.Fprintf(&b, "%s: kept as it is: %s\n", conversionLine(kept.ID), conversionLine(kept.Reason))
		}
		_, err = io.WriteString(out, b.String())
	}
	if err == nil && len(report.Skipped) > 0 {
		return errReported
	}
	return err
}
