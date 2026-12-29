package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"gx/internal/profile"
)

const modGuide = `gx mod

Install and manage gx mods

Usage:
  gx mod <list|show|add|update|enable|disable|remove> ...

Commands:
  list           List installed mods
  show NAME      Show details for an installed mod
  add SOURCE     Install a mod from a folder or Git URL[@ref]
  update [NAME]  Update one mod, or every installed mod
  enable NAME    Enable an installed mod (alias: on)
  disable NAME   Disable an installed mod (alias: off)
  remove NAME    Remove an installed mod (alias: rm)

Options:
  --yes   Skip the install or update confirmation prompt
  --json  Print JSON output for list or show`

const modUsage = "gx mod [list [--json]] | gx mod update [NAME] [--yes] | gx mod add SOURCE [--yes] | gx mod show NAME [--json] | gx mod <enable|disable|remove> NAME (aliases: on, off, rm)"

func modCommand(storage string, args []string, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ui := modConsole{program: "gx mod", stdin: os.Stdin, notes: os.Stderr}
	return ui.run(ctx, storage, args, out)
}

// The CLI can prompt on stdin. The session composer owns its input and
// confirms a preview by rerunning the slash command with --yes.
type modConsole struct {
	program string
	stdin   *os.File
	notes   io.Writer
}

var errModPreview = errors.New("mod preview displayed")

func sessionMods(ctx context.Context, storage string, args []string, out io.Writer) error {
	ui := modConsole{program: "/mods", notes: out}
	err := ui.run(ctx, storage, args, out)
	if errors.Is(err, errReported) {
		return nil
	}
	return err
}

func (ui modConsole) run(ctx context.Context, storage string, args []string, out io.Writer) error {
	usage := strings.ReplaceAll(modUsage, "gx mod", ui.program)
	if ui.stdin == nil {
		usage = strings.ReplaceAll(usage, " [--json]", "")
	}
	if len(args) > 0 && (args[0] == "help" || slices.Contains(args, "--help") || slices.Contains(args, "-h")) {
		if sub := ui.verbUsage(args[0]); sub != "" {
			usage = "usage: " + sub
		} else if ui.stdin != nil {
			usage = modGuide
		}
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	if ui.stdin == nil && slices.Contains(args, "--json") {
		return errors.New("unknown flag --json")
	}
	if len(args) == 0 {
		return ui.listModCommand(storage, nil, out)
	}
	if args[0] == "update" {
		return ui.updateModCommand(ctx, storage, args[1:], out)
	}
	if args[0] == "add" {
		return ui.addModCommand(ctx, storage, args[1:], out)
	}
	if args[0] == "show" {
		return ui.showModCommand(storage, args[1:], out)
	}
	if args[0] == "list" || args[0] == "ls" {
		return ui.listModCommand(storage, args[1:], out)
	}
	if args[0] == "remove" || args[0] == "rm" {
		if len(args) != 2 {
			return &usageError{ui.program + " remove needs one mod NAME.\nusage: " + ui.program + " remove NAME"}
		}
		if strings.HasPrefix(args[1], "-") {
			return &usageError{"unknown flag " + transcriptLabel(args[1])}
		}
		if err := profile.RemoveMod(storage, args[1]); err != nil {
			return fmt.Errorf("mod remove: %s", transcriptLabel(err.Error()))
		}
		_, err := fmt.Fprintf(out, "Removed %s.\n", args[1])
		return err
	}
	if len(args) != 2 {
		return &usageError{usage}
	}
	var enabled bool
	switch args[0] {
	case "enable", "on":
		enabled = true
	case "disable", "off":
	default:
		return &usageError{usage}
	}
	if err := profile.SetModEnabled(storage, args[1], enabled); err != nil {
		return err
	}
	action := "Disabled"
	if enabled {
		action = "Enabled"
	}
	_, err := fmt.Fprintf(out, "%s %s.\n", action, args[1])
	return err
}

func (ui modConsole) verbUsage(verb string) string {
	switch verb {
	case "list", "ls":
		verb = "list"
	case "show":
		verb = "show NAME"
	case "add":
		return ui.program + " add [--yes] <folder|git URL[@ref]>"
	case "update":
		return ui.program + " update [--yes] [NAME]"
	case "on", "enable":
		return ui.program + " enable NAME"
	case "off", "disable":
		return ui.program + " disable NAME"
	case "rm", "remove":
		return ui.program + " remove NAME"
	default:
		return ""
	}
	if ui.stdin != nil {
		verb += " [--json]"
	}
	return ui.program + " " + verb
}

func (ui modConsole) listModCommand(storage string, args []string, out io.Writer) error {
	asJSON := slices.Contains(args, "--json")
	problem := ""
	for _, arg := range args {
		if arg == "--json" {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			problem = "unknown flag " + transcriptLabel(arg)
			break
		}
		problem = ui.program + " list takes no arguments."
	}
	if problem != "" {
		if asJSON {
			if err := json.NewEncoder(out).Encode(map[string]string{"kind": "mod_list", "error": problem, "code": "InvalidLocalSurfaceArgs"}); err != nil {
				return err
			}
			return errors.Join(errReported, &usageError{problem})
		}
		return &usageError{problem + "\nusage: " + ui.verbUsage("list")}
	}
	list, err := profile.ListMods(storage)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(list)
	}
	return ui.printMods(out, list)
}

func modCell(s string, limit int) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' })
	s = strings.Join(words, " ")
	var b strings.Builder
	boundary := 0
	for len(s) > 0 {
		_, size := utf8.DecodeRuneInString(s)
		token := transcriptLabel(s[:size])
		if b.Len()+len(token) > limit {
			return b.String()[:boundary] + "..."
		}
		b.WriteString(token)
		if b.Len() <= limit-3 {
			boundary = b.Len()
		}
		s = s[size:]
	}
	return b.String()
}

func (ui modConsole) printMods(out io.Writer, list profile.ModList) error {
	if list.Count == 0 {
		_, err := fmt.Fprintln(out, "No mods installed. Add one with: "+ui.program+" add <folder|url>")
		return err
	}
	rows := [][4]string{{"NAME", "VERSION", "STATUS", "SOURCE"}}
	for _, mod := range list.Mods {
		row := [4]string{modCell(mod.Name, 128), "-", mod.Status, "-"}
		if mod.Version != nil {
			row[1] = *mod.Version
		}
		if mod.Source != nil {
			row[3] = modCell(*mod.Source, 240)
		}
		rows = append(rows, row)
	}
	var widths [3]int
	for _, row := range rows {
		for j := range widths {
			widths[j] = max(widths[j], uniseg.StringWidth(row[j]))
		}
	}
	var b strings.Builder
	for i, row := range rows {
		for j, cell := range row {
			b.WriteString(cell)
			if j < len(widths) {
				b.WriteString(strings.Repeat(" ", 2+widths[j]-uniseg.StringWidth(cell)))
			}
		}
		b.WriteByte('\n')
		if i > 0 && list.Mods[i-1].Error != nil {
			fmt.Fprintln(&b, "  error:", *list.Mods[i-1].Error)
		}
	}
	if list.OverLimit {
		b.WriteString("More than 32 mods are installed; extra mods were skipped.\n")
	}
	_, err := io.WriteString(out, b.String())
	return err
}
