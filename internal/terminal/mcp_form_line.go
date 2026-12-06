package terminal

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"gx/internal/mcp"
)

// LineFormConfirmation presents numbered choices on the one-shot terminal.
// Scalar input has its own prompt so numbers and control labels remain literal values.
func LineFormConfirmation(in *bufio.Reader, out io.Writer, beforePrompt func()) mcp.Confirmation {
	read := func(ctx context.Context) (string, error) {
		type result struct {
			text string
			err  error
		}
		ch := make(chan result, 1)
		go func() {
			line, err := in.ReadString('\n')
			ch <- result{strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), err}
		}()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case r := <-ch:
			return r.text, r.err
		}
	}
	selectAnswer := func(ctx context.Context, text string, options []string, free bool) (formSelection, error) {
		cancelled := formSelection{index: -1}
		if err := ctx.Err(); err != nil {
			return cancelled, err
		}
		beforePrompt()
		if _, err := fmt.Fprintln(out, "\n"+text); err != nil {
			return cancelled, err
		}
		if !free {
			for i, label := range options {
				if _, err := fmt.Fprintf(out, "  %d. %s\n", i+1, formLabel(label)); err != nil {
					return cancelled, err
				}
			}
			for {
				if _, err := fmt.Fprint(out, "Choose a number or option: "); err != nil {
					return cancelled, err
				}
				line, err := read(ctx)
				if err == io.EOF {
					return cancelled, nil
				}
				if err != nil {
					return cancelled, err
				}
				line = strings.TrimSpace(line)
				n, err := strconv.Atoi(line)
				if err != nil {
					if i := slices.Index(options, line); i >= 0 {
						return formSelection{index: i}, nil
					}
				}
				if err != nil || n < 1 || n > len(options) {
					continue
				}
				return formSelection{index: n - 1}, nil
			}
		}
		if _, err := fmt.Fprint(out, "Enter a value: "); err != nil {
			return cancelled, err
		}
		line, err := read(ctx)
		if err == io.EOF {
			return cancelled, nil
		}
		if err != nil {
			return cancelled, err
		}
		return formSelection{index: len(options), text: line}, nil
	}
	return formPresenter{selectAnswer: selectAnswer, lineMode: true}.confirmMCP
}
