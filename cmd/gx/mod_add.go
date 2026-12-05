package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
	"gx/internal/profile"
)

func addModCommand(storage string, args []string, in *os.File, out, notes io.Writer) error {
	var sources []string
	yes := false
	for _, arg := range args {
		switch {
		case arg == "--yes":
			yes = true
		case strings.HasPrefix(arg, "-"):
			return &usageError{"unknown flag " + transcriptLabel(arg)}
		default:
			sources = append(sources, arg)
		}
	}
	if len(sources) != 1 {
		return &usageError{"usage: gx mod add FOLDER [--yes]"}
	}
	confirm := func(s profile.ModShow) error {
		var b strings.Builder
		fmt.Fprintf(&b, "Mod: %s (%s)\n  source       %s\n", s.Name, *s.Version, modCell(*s.Source, 1024))
		if strings.TrimSpace(s.Description) != "" {
			fmt.Fprintf(&b, "  description  %s\n", modCell(s.Description, 512))
		}
		writeModAssets(&b, s)
		if _, err := io.WriteString(notes, b.String()); err != nil {
			return err
		}
		if yes {
			return nil
		}
		if !term.IsTerminal(in.Fd()) {
			fmt.Fprintln(notes, "\nCannot confirm installation without a terminal. Re-run with --yes to install.")
			return errReported
		}
		if _, err := fmt.Fprintf(notes, "\nInstall %s? [y/N] ", s.Name); err != nil {
			return err
		}
		answer, err := bufio.NewReader(io.LimitReader(in, 256)).ReadString('\n')
		if err != nil || !strings.EqualFold(strings.TrimSpace(answer), "y") {
			fmt.Fprintln(notes, "Cancelled.")
			return errReported
		}
		return nil
	}
	s, err := profile.InstallLocalMod(storage, sources[0], confirm)
	if errors.Is(err, errReported) {
		return err
	}
	if err != nil {
		return fmt.Errorf("mod add: %s", transcriptLabel(err.Error()))
	}
	_, err = fmt.Fprintf(out, "Installed %s (%s).\n", s.Name, *s.Version)
	return err
}
