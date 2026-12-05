package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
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
		return &usageError{"usage: gx mod add SOURCE [--yes]"}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	confirm := func(s profile.ModShow) error {
		if _, err := io.WriteString(notes, modPreview(s)); err != nil {
			return err
		}
		if yes {
			return nil
		}
		if !term.IsTerminal(in.Fd()) {
			fmt.Fprintln(notes, "\nCannot confirm installation without a terminal. Re-run with --yes to install.")
			return errReported
		}
		return confirmModChange(ctx, in, notes, "Install", s.Name)
	}

	s, err := profile.InstallMod(ctx, storage, sources[0], confirm)
	if errors.Is(err, errReported) {
		return err
	}
	if err != nil {
		return fmt.Errorf("mod add: %s", transcriptLabel(err.Error()))
	}
	_, err = fmt.Fprintf(out, "Installed %s (%s).\n", s.Name, *s.Version)
	return err
}

func modPreview(s profile.ModShow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Mod: %s (%s)\n  source       %s\n", s.Name, *s.Version, modCell(*s.Source, 1024))
	if s.Commit != nil {
		fmt.Fprintf(&b, "  commit       %s\n", *s.Commit)
	}
	if strings.TrimSpace(s.Description) != "" {
		fmt.Fprintf(&b, "  description  %s\n", modCell(s.Description, 512))
	}
	writeModAssets(&b, s)
	return b.String()
}

func confirmModChange(ctx context.Context, in *os.File, notes io.Writer, action, name string) error {
	if _, err := fmt.Fprintf(notes, "\n%s %s? [y/N] ", action, name); err != nil {
		return err
	}
	decision := make(chan bool, 1)
	go func() {
		answer, err := bufio.NewReader(io.LimitReader(in, 256)).ReadString('\n')
		decision <- err == nil && strings.EqualFold(strings.TrimSpace(answer), "y")
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case yes := <-decision:
		if yes {
			return nil
		}
	}
	fmt.Fprintln(notes, "Cancelled.")
	return errReported
}
