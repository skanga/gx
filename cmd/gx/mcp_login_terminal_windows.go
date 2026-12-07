package main

import "context"

func loginTerminalGone() bool { return false }

func watchLoginTerminal(ctx context.Context, run func(context.Context) error) error {
	return run(ctx)
}
