package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/charmbracelet/x/term"
	"gx/internal/gateway"
	"os"
	"strconv"
	"strings"
	"time"
)

func pickLoginTeam(ctx context.Context, teams []gateway.LoginTeam, selected int) (int, error) {
	fmt.Println("Select a Vercel team for AI Gateway:")
	for i, t := range teams {
		label := t.Name + " (" + t.Slug + ")"
		if mark := t.AccessLabel(); mark != "" {
			label += " · " + mark
		}
		fmt.Printf("  %d. %s\n", i+1, label)
	}
	if term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) {
		names := make([]string, len(teams))
		for i := range teams {
			names[i] = teams[i].Slug
		}
		return pickLoginKeys(ctx, "Team", names, selected)
	}
	lines := bufio.NewScanner(os.Stdin)
	type answer struct {
		index int
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		for {
			fmt.Printf("Team [%d]: ", selected+1)
			if !lines.Scan() {
				done <- answer{0, errors.New("team selection cancelled")}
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
		return 0, ctx.Err()
	case a := <-done:
		return a.index, a.err
	}
}

// Only the sign-in command owns stdin while the picker is open.
func pickLoginKeys(ctx context.Context, label string, names []string, selected int) (int, error) {
	fd := os.Stdin.Fd()
	old, err := term.MakeRaw(fd)
	if err != nil {
		return 0, err
	}
	defer func() { term.Restore(fd, old); fmt.Println() }()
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
	draw := func() {
		fmt.Printf("\r\x1b[2K%s [%d]: %s (↑/↓, Enter or number)", label, selected+1, names[selected])
	}
	draw()
	var escape <-chan time.Time
	var sequence bool
	for {
		readNext <- struct{}{}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-escape:
			return 0, fmt.Errorf("%s selection cancelled", strings.ToLower(label))
		case key, ok := <-keys:
			if !ok || key == 3 || key == 4 {
				return 0, fmt.Errorf("%s selection cancelled", strings.ToLower(label))
			}
			if escape != nil {
				if !sequence && (key == '[' || key == 'O') {
					sequence = true
					continue
				}
				if sequence {
					switch key {
					case 'A':
						selected = (selected + len(names) - 1) % len(names)
					case 'B':
						selected = (selected + 1) % len(names)
					}
					draw()
				}
				escape = nil
				sequence = false
				continue
			}
			switch key {
			case 27:
				escape = time.After(50 * time.Millisecond)
			case '\r', '\n':
				return selected, nil
			default:
				if key >= '1' && key <= '9' && int(key-'1') < len(names) {
					return int(key - '1'), nil
				}
			}
		}
	}
}
