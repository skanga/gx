package main

import (
	"context"
	"os"
)

func terminalHungUp(*os.File) bool { return false }

func loginTerminalGone() bool { return false }

func watchLoginTerminal(ctx context.Context, run func(context.Context) error) error {
	return run(ctx)
}
