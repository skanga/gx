package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"gx/internal/displaywidth"
	"gx/internal/gateway"
	"gx/internal/profile"
)

func teamCommand(ctx context.Context, storage, connectionID, fallback string) error {
	teams, err := gateway.LoadTeams(ctx)
	if errors.Is(err, gateway.ErrNoVercelLogin) {
		return errors.New("run gx login first")
	}
	if errors.Is(err, gateway.ErrTeamListUnavailable) {
		return errors.New("failed to list Vercel teams")
	}
	if err != nil {
		return err
	}
	idx := teams.Current
	if len(teams.Teams) > 1 {
		idx, err = pickLoginTeam(ctx, teams.Teams, idx)
		if errors.Is(err, errLoginSelectionCancelled) {
			return errors.New("no team selected")
		}
		if err != nil {
			return err
		}
	}
	selected := teams.Teams[idx]
	if selected.Limited {
		return errors.New("the selected team needs its own sign-in, such as SAML single sign-on; choose it with /login in gx")
	}
	if selected.Refused() {
		return errors.New("selected team could not access AI Gateway")
	}
	preferred, err := profile.Model(storage, connectionID)
	if err != nil {
		return err
	}
	current, err := profile.SelectedProvider(storage)
	if err != nil {
		return err
	}
	if current == "" {
		current = fallback
	}
	team, err := teams.Apply(ctx, selected.ID, preferred, current == "gateway", nil)
	if err != nil {
		return err
	}
	fmt.Printf("Selected Vercel team: %s (%s).\n", team.Name, team.Slug)
	if team.Warning != "" {
		fmt.Fprintln(os.Stderr, team.Warning)
		return nil
	}
	selection, err := team.PrepareActivation(ctx)
	if err != nil {
		return err
	}
	if err := selection.Save(ctx, storage, connectionID); err != nil {
		return err
	}
	if selection.PassNotice != "" {
		fmt.Println(selection.PassNotice)
	}
	if switched := providerSwitchNotice(current, "gateway", selection.Model); switched != "" {
		fmt.Println(switched)
	}
	return nil
}

func pickLoginTeam(ctx context.Context, teams []gateway.LoginTeam, selected int) (int, error) {
	if loginTerminalGone() {
		return 0, errTerminalHangup
	}
	const heading = "\nSelect a Vercel team for AI Gateway:\nModel requests will use the selected team. Gateway access may require billing or API setup.\n"
	interactive := term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd())
	rows := make([]string, len(teams))
	for i, team := range teams {
		label := team.Name + " (" + team.Slug + ")"
		if mark := team.AccessLabel(); mark != "" {
			label += " (" + mark + ")"
		} else if interactive && team.Current {
			label += " (current)"
		}
		if !interactive && i == selected {
			label += " (default)"
		}
		rows[i] = gateway.SafeLine(label)
	}
	if interactive {
		return pickLoginKeys(ctx, heading, rows, selected)
	}
	fmt.Print(heading, "\n")
	for i, row := range rows {
		fmt.Printf("  %d. %s\n", i+1, row)
	}
	lines := bufio.NewScanner(os.Stdin)
	type answer struct {
		index int
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		for {
			if loginTerminalGone() {
				done <- answer{err: errTerminalHangup}
				return
			}
			fmt.Printf("Team [%d]: ", selected+1)
			if !lines.Scan() {
				if loginTerminalGone() {
					done <- answer{err: errTerminalHangup}
				} else {
					done <- answer{index: selected, err: lines.Err()}
				}
				return
			}
			input := strings.TrimSpace(lines.Text())
			if input == "" {
				done <- answer{index: selected}
				return
			}
			if n, err := strconv.Atoi(input); err == nil && n >= 1 && n <= len(teams) {
				done <- answer{index: n - 1}
				return
			}
			fmt.Println("Enter a team number from the list.")
		}
	}()
	select {
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	case a := <-done:
		return a.index, a.err
	}
}

// Only the sign-in command owns stdin while the picker is open.
func pickLoginKeys(ctx context.Context, heading string, rows []string, selected int) (int, error) {
	var index int
	err := watchLoginTerminal(ctx, func(ctx context.Context) error {
		var err error
		index, err = readLoginChoice(ctx, heading, rows, selected)
		return err
	})
	return index, err
}

func readLoginChoice(ctx context.Context, heading string, rows []string, selected int) (int, error) {
	fd := os.Stdin.Fd()
	old, err := term.MakeRaw(fd)
	if err != nil {
		return 0, err
	}
	defer term.Restore(fd, old)
	fmt.Print(strings.ReplaceAll(heading, "\n", "\r\n"), "\r\n")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	keys := make(chan byte)
	readNext := make(chan struct{}, 1)
	go func() {
		defer close(keys)
		var b [1]byte
		for {
			select {
			case <-ctx.Done():
				return
			case <-readNext:
			}
			n, err := os.Stdin.Read(b[:])
			if err != nil || n == 0 {
				return
			}
			select {
			case keys <- b[0]:
			case <-ctx.Done():
				return
			}
		}
	}()
	var previous []string
	draw := func() {
		cols, _, err := term.GetSize(os.Stdout.Fd())
		if err != nil || cols < 1 {
			cols = 80
		}
		frame, lines := loginPickerFrame(rows, selected, cols, previous)
		fmt.Print(frame)
		previous = lines
	}
	draw()
	var escape <-chan time.Time
	var sequence []byte
	for {
		readNext <- struct{}{}
		select {
		case <-ctx.Done():
			return 0, context.Cause(ctx)
		case <-escape:
			return 0, errLoginSelectionCancelled
		case key, ok := <-keys:
			if !ok || key == 3 || key == 4 {
				return 0, errLoginSelectionCancelled
			}
			if escape != nil {
				sequence = append(sequence, key)
				if sequence[0] != '[' && sequence[0] != 'O' {
					return 0, errLoginSelectionCancelled
				}
				if len(sequence) < 7 && (len(sequence) == 1 || !(key >= 'A' && key <= 'Z' || key == '~')) {
					escape = time.After(25 * time.Millisecond)
					continue
				}
				if len(sequence) == 2 {
					switch key {
					case 'A':
						selected = (selected + len(rows) - 1) % len(rows)
						draw()
					case 'B':
						selected = (selected + 1) % len(rows)
						draw()
					}
				}
				escape = nil
				sequence = sequence[:0]
				continue
			}
			switch key {
			case 27:
				escape = time.After(25 * time.Millisecond)
			case '\r', '\n':
				return selected, nil
			default:
				if key >= '1' && key <= '9' && int(key-'1') < len(rows) {
					return int(key - '1'), nil
				}
			}
		}
	}
}

var errLoginSelectionCancelled = errors.New("selection cancelled")

func loginPickerFrame(rows []string, selected, columns int, previous []string) (string, []string) {
	var frame strings.Builder
	if len(previous) > 0 {
		lines := 0
		for _, row := range previous {
			lines += displaywidth.WrappedLines(row, columns)
		}
		fmt.Fprintf(&frame, "\x1b[%dA\r\x1b[J", lines)
	}
	lines := make([]string, len(rows))
	for i, row := range rows {
		marker := "    "
		if i == selected {
			marker = "  › "
		}
		line := fmt.Sprintf("%s%d. %s", marker, i+1, row)
		if columns <= 1 {
			line = ""
		} else if displaywidth.Width(line) >= columns {
			line = displaywidth.Prefix(line, columns-2) + "…"
		}
		lines[i] = line
		fmt.Fprintf(&frame, "\x1b[2K%s\r\n", line)
	}
	return frame.String(), lines
}
