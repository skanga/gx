package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"gx/internal/profile"
)

const modUsage = "gx mod [list [--json]] | gx mod update [NAME] [--yes] | gx mod add SOURCE [--yes] | gx mod show NAME [--json] | gx mod <enable|disable|remove> NAME (aliases: on, off, rm)"

func modCommand(storage string, args []string, out io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := fmt.Fprintln(out, modUsage)
		return err
	}
	if len(args) == 0 {
		return listModCommand(storage, nil, out)
	}
	if args[0] == "update" {
		return updateModCommand(storage, args[1:], os.Stdin, out, os.Stderr)
	}
	if args[0] == "add" {
		return addModCommand(storage, args[1:], os.Stdin, out, os.Stderr)
	}
	if args[0] == "show" {
		return showModCommand(storage, args[1:], out)
	}
	if args[0] == "list" || args[0] == "ls" {
		return listModCommand(storage, args[1:], out)
	}
	if args[0] == "remove" || args[0] == "rm" {
		if len(args) != 2 {
			return &usageError{"gx mod remove needs one mod NAME.\nusage: gx mod remove NAME"}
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
		return &usageError{modUsage}
	}
	var enabled bool
	switch args[0] {
	case "enable", "on":
		enabled = true
	case "disable", "off":
	default:
		return &usageError{modUsage}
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

func listModCommand(storage string, args []string, out io.Writer) error {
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
		problem = "gx mod list takes no arguments."
	}
	if problem != "" {
		if asJSON {
			if err := json.NewEncoder(out).Encode(map[string]string{"kind": "mod_list", "error": problem, "code": "InvalidLocalSurfaceArgs"}); err != nil {
				return err
			}
			return errors.Join(errReported, &usageError{problem})
		}
		return &usageError{problem + "\nusage: gx mod list [--json]"}
	}
	list, err := profile.ListMods(storage)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(list)
	}
	return printMods(out, list)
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

func printMods(out io.Writer, list profile.ModList) error {
	if list.Count == 0 {
		_, err := fmt.Fprintln(out, "No mods installed. Add one with: gx mod add <folder|url>")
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
