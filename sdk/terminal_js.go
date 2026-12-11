package sdk

import (
	"context"
	"io"

	"gx/internal/terminal"
)

// RunTerminal runs the gx composer and interactive agent in a browser terminal.
func RunTerminal(in io.Reader, out io.Writer, opts Options, size func() (int, int), resized <-chan struct{}, ready func()) error {
	a, err := openAgent(context.Background(), opts)
	if err != nil {
		return err
	}
	t := terminal.Terminal{Agent: a, Repo: opts.Workspace, Storage: opts.StateDir, Model: opts.Model, Out: out,
		Host: &terminal.HostTerminal{Size: size, Resized: resized, Ready: ready}}
	return t.Run(in, false)
}
