package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"

	"gx/internal/agent"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/terminal"
	"gx/internal/workspace"
)

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// repositoryRoot groups sessions and instructions by worktree, including linked
// worktrees whose .git entry is a file. Plain directories remain valid workspaces.
func repositoryRoot(start string) string {
	for dir := start; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return start
		}
	}
}

func run() error {
	cli := flag.NewFlagSet("gx", flag.ContinueOnError)
	protocol := cli.String("provider", env("GX_PROVIDER", "chat"), "chat or codex")
	base := cli.String("base-url", os.Getenv("GX_BASE_URL"), "provider API base URL")
	model := cli.String("model", os.Getenv("GX_MODEL"), "model name")
	mode := cli.String("mode", env("GX_MODE", "auto"), "auto, ask or full-access")
	resume := cli.Bool("resume", false, "resume the last session in this repository")
	if err := cli.Parse(os.Args[1:]); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if cli.Arg(0) == "help" {
		cli.PrintDefaults()
		return nil
	}
	if *protocol != "chat" && *protocol != "codex" {
		return fmt.Errorf("unknown provider %q", *protocol)
	}
	if *mode != "auto" && *mode != "ask" && *mode != "full-access" {
		return fmt.Errorf("unknown permission mode %q", *mode)
	}
	storage := os.Getenv("GX_HOME")
	if storage == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		storage = filepath.Join(config, "gx")
	}
	client := &provider.Client{Protocol: *protocol, Model: *model, BaseURL: *base, AuthPath: filepath.Join(storage, "codex-auth.json")}
	if *protocol == "codex" && *base != "" {
		client.APIKey = os.Getenv("GX_API_KEY")
	}
	if *protocol == "chat" {
		client.APIKey = env("GX_API_KEY", os.Getenv("OPENAI_API_KEY"))
	}
	switch cli.Arg(0) {
	case "login", "logout":
		client.Protocol = "codex"
		if cli.Arg(0) == "logout" {
			return client.Logout()
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return client.Login(ctx, func(s string) { fmt.Fprintln(os.Stdout, s) })
	case "":
	default:
		return fmt.Errorf("unknown command %q (use gx -h)", cli.Arg(0))
	}
	repo, err := os.Getwd()
	if err != nil {
		return err
	}
	repo = repositoryRoot(repo)
	w, err := workspace.Open(repo, client.AuthPath)
	if err != nil {
		return err
	}
	s, err := session.Open(storage, repo, *resume)
	if err != nil {
		return err
	}
	a := &agent.Agent{Session: s, Workspace: w, Provider: client, Mode: *mode}
	term := terminal.Terminal{Agent: a, Storage: storage, Repo: repo, Out: os.Stdout}
	return term.Run(os.Stdin, *resume)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gx:", err)
		os.Exit(1)
	}
}
