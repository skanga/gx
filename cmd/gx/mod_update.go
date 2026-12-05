package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/x/term"
	"gx/internal/profile"
)

func (ui modConsole) updateModCommand(ctx context.Context, storage string, args []string, out io.Writer) error {
	in, notes := ui.stdin, ui.notes
	var names []string
	yes := false
	for _, arg := range args {
		switch {
		case arg == "--yes":
			yes = true
		case strings.HasPrefix(arg, "-"):
			return &usageError{"unknown flag " + transcriptLabel(arg)}
		default:
			names = append(names, arg)
		}
	}
	if len(names) > 1 {
		return &usageError{"usage: " + ui.program + " update [NAME] [--yes]"}
	}
	batch := len(names) == 0
	if batch {
		list, err := profile.ListMods(storage)
		if err != nil {
			return err
		}
		for _, m := range list.Mods {
			names = append(names, m.Name)
		}
		if len(names) == 0 {
			_, err = fmt.Fprintln(out, "No mods installed.")
			return err
		}
	}
	confirm := func(s profile.ModShow, d profile.ModChanges) error {
		tty := in != nil && term.IsTerminal(in.Fd())
		if in != nil && batch && !yes && !tty {
			fmt.Fprintf(notes, "%s: update adds or changes what the mod runs or sends; run gx mod update %s --yes\n", s.Name, s.Name)
			return errReported
		}
		var b strings.Builder
		b.WriteString(modPreview(s))
		b.WriteByte('\n')
		if d.Command {
			b.WriteString("This update adds or changes a sign-in command.\n")
		}
		if d.MCP {
			b.WriteString("This update adds or changes an MCP server.\n")
		}
		if d.Files {
			b.WriteString("This update changes the files of a mod that runs a program.\n")
		}
		if d.Sends {
			b.WriteString("This update changes what the mod sends, or where it sends it.\n")
		}
		if _, err := io.WriteString(notes, b.String()); err != nil {
			return err
		}
		if yes {
			return nil
		}
		if in == nil {
			fmt.Fprintf(notes, "\nRun /mods update %s --yes to update.\n", s.Name)
			return errModPreview
		}
		if !tty {
			fmt.Fprintln(notes, "\nCannot confirm update without a terminal. Re-run with --yes to update.")
			return errReported
		}
		return confirmModChange(ctx, in, notes, "Update", s.Name)
	}
	var result error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		r, err := profile.UpdateMod(ctx, storage, name, confirm)
		if err != nil {
			if errors.Is(err, errModPreview) {
				continue
			}
			if !errors.Is(err, errReported) {
				fmt.Fprintf(notes, "%s update: %s.\n", ui.program, transcriptLabel(err.Error()))
			}
			result = errReported
			continue
		}
		message := ""
		switch {
		case r.Pinned != "":
			if batch {
				message = name + ": pinned at " + r.Pinned + ", skipped"
			} else {
				message = name + " is pinned at " + r.Pinned + "."
			}
		case r.Current:
			if batch {
				message = name + ": already up to date"
			} else {
				message = name + " is already up to date."
			}
		case r.Commit != "":
			old := "unknown"
			if len(r.Previous) >= 7 {
				old = r.Previous[:7]
			}
			change := old + " -> " + r.Commit[:7]
			if batch {
				message = name + ": updated " + change
			} else {
				message = "Updated " + name + ": " + change + "."
			}
		default:
			if batch {
				message = name + ": updated from folder"
			} else {
				message = "Updated " + name + " from folder."
			}
		}
		if _, err := fmt.Fprintln(out, message); err != nil {
			return err
		}
	}
	return result
}
