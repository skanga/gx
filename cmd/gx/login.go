package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/term"
	"gx/internal/gateway"
	"gx/internal/googleauth"
	"gx/internal/mcp"
	"gx/internal/terminal"
)

func loginGoogle(ctx context.Context, activate func(context.Context, string) error) error {
	ui := googleauth.LoginUI{
		Present: func(link string) {
			fmt.Fprintln(os.Stdout, "Open this URL to sign in with Google:")
			fmt.Fprintln(os.Stdout, link)
			fmt.Fprintln(os.Stdout, "Paste the full callback URL and press Enter if the browser cannot reach 127.0.0.1.")
			mcp.OpenBrowser(ctx, link)
		},
		ReadLine: terminal.NewLimitedPromptReader(os.Stdin, 4096),
		Notice:   func(s string) { fmt.Fprintln(os.Stdout, s) },
	}
	if term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stderr.Fd()) {
		ui.ConfirmConsent = func(ctx context.Context) (bool, error) {
			fmt.Fprint(os.Stderr, "Google did not grant permission to run Gemini models on your plan. Retry sign-in and ask for permission again? [y/N] ")
			answer, err := ui.ReadLine(ctx)
			answer = strings.TrimSpace(answer)
			return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"), err
		}
	}
	email, err := googleauth.Login(ctx, ui)
	if err == nil {
		err = activate(ctx, "google")
	}
	if err == nil {
		fmt.Println(googleauth.ConnectedNotice(email))
		_ = googleauth.RetryDisconnect(ctx)
	}
	return err
}

// Login and logout use the Gateway account when no provider is named.
func gatewayLogin(command []string, activate func(context.Context, string) error) (bool, error) {
	verb, args := command[0], command[1:]
	usage := "gx login [vercel|google|codex|grok] [--api-key]"
	if verb == "logout" {
		usage = "gx logout [codex | vercel | grok | google [--disconnect]]"
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(usage)
		return true, nil
	}
	if verb == "login" {
		options, err := parseCommandArgs(args, []string{"--api-key"})
		if err != nil {
			return true, &usageError{err.Error() + "\nusage: " + usage}
		}
		name := "vercel"
		if len(options.words) > 1 {
			return true, &usageError{"usage: " + usage}
		}
		if len(options.words) == 1 {
			name = strings.ToLower(options.words[0])
			switch name {
			case "gateway", "ai-gateway":
				name = "vercel"
			case "vercel", "google", "codex", "grok":
			default:
				return true, &usageError{"usage: " + usage}
			}
		}
		if _, key := options.values["--api-key"]; key {
			if name != "vercel" && name != "google" {
				return true, &usageError{"--api-key works only with vercel or google"}
			}
			return true, pasteLoginKey(name)
		}
		if len(options.words) == 0 && term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) {
			ctx, stop := askContext()
			defer stop()
			names := []string{"vercel", "google", "codex", "grok"}
			fmt.Println("Select a provider to sign in to:")
			for i, provider := range names {
				fmt.Printf("  %d. %s\n", i+1, provider)
			}
			i, err := pickLoginKeys(ctx, "Provider", names, 0)
			if err != nil {
				return true, err
			}
			name = names[i]
		}
		args = []string{name}
	} else if len(args) == 0 {
		args = []string{"vercel"}
	}
	if len(args) == 1 && args[0] == "codex" {
		return false, nil
	}
	if verb == "logout" && slices.Contains(args, "--disconnect") {
		if !slices.Contains(args, "google") {
			return true, &usageError{"--disconnect works only with google"}
		}
		if len(args) != 2 {
			return true, &usageError{"usage: " + usage}
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		notice, warning, err := googleauth.Disconnect(ctx)
		if notice != "" {
			fmt.Println(notice)
		}
		if warning != "" {
			fmt.Fprintln(os.Stderr, warning)
		}
		return true, err
	}
	if verb == "login" && len(args) == 1 && args[0] == "grok" {
		ctx, stop := askContext()
		defer stop()
		err := watchLoginTerminal(ctx, func(ctx context.Context) error {
			err := gateway.GrokLogin(ctx, func(link string) {
				fmt.Fprintln(os.Stdout, "Open this URL to sign in with Grok:")
				fmt.Fprintln(os.Stdout, link)
				fmt.Fprintln(os.Stdout, "\nWaiting for browser authorization...")
				fmt.Fprintln(os.Stdout, "Paste the code shown by xAI and press enter if the browser doesn't return.")
				if os.Getenv("GX_NO_OPEN_BROWSER") == "" {
					mcp.OpenBrowser(ctx, link)
				}
			}, terminal.NewLimitedPromptReader(os.Stdin, 4096))
			if err == nil {
				fmt.Println("Signed in to Grok.")
				_ = gateway.RetryGrokSignOuts(ctx)
			}
			return err
		})
		var interrupted terminal.ExitSignal
		if errors.As(context.Cause(ctx), &interrupted) {
			return true, interrupted
		}
		return true, err
	}
	if verb == "logout" && len(args) == 1 && args[0] == "grok" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		result, err := gateway.GrokLogout(ctx)
		if result.Deleted {
			fmt.Println("Signed out of Grok.")
		} else if err == nil {
			fmt.Println("No Grok login session found.")
		}
		if result.Unconfirmed {
			msg := "gx logout: local Grok session removed, but remote revocation could not be confirmed"
			if !result.Deleted {
				msg = "gx logout: an earlier Grok sign-out could not be confirmed"
			}
			if result.RetryKept {
				msg += "; gx will try again later"
			}
			fmt.Fprintln(os.Stderr, msg)
		}
		return true, err
	}
	if slices.Contains(args, "google") {
		switch {
		case verb == "login" && len(args) == 1:
			ctx, stop := askContext()
			defer stop()
			err := watchLoginTerminal(ctx, func(ctx context.Context) error {
				return loginGoogle(ctx, activate)
			})
			var interrupted terminal.ExitSignal
			if errors.As(context.Cause(ctx), &interrupted) {
				return true, interrupted
			}
			return true, err
		case verb == "logout" && len(args) == 1:
			message, err := googleauth.Logout(context.Background())
			if err == nil {
				fmt.Println(message)
			}
			return true, err
		default:
			return true, fmt.Errorf("usage: %s", usage)
		}
	}
	if verb == "logout" && len(args) == 1 && args[0] == "vercel" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		result, err := gateway.VercelLogout(ctx)
		if result.Deleted || err == nil {
			fmt.Println(result.Message())
		}
		if msg := result.Warning(); msg != "" {
			fmt.Fprintln(os.Stderr, msg)
		}
		return true, err
	}
	if verb != "login" {
		return true, fmt.Errorf("usage: %s", usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.Signal(1))
	defer stop()
	err := gateway.DeviceLogin(ctx, func(page, code string) { fmt.Printf("Open %s and verify code %s.\n", page, code) }, pickLoginTeam)
	if err == nil {
		err = activate(ctx, "gateway")
	}
	if err == nil {
		fmt.Println("Signed in to Vercel.")
		result, retryErr := gateway.RetryVercelSignOuts(ctx)
		if msg := result.Warning(); msg != "" {
			fmt.Fprintln(os.Stderr, msg)
		}
		if retryErr != nil {
			fmt.Fprintln(os.Stderr, "Could not retry earlier Vercel sign-outs.")
		}
	}
	return true, err
}

func pasteLoginKey(name string) error {
	store, prompt := gateway.StoreKey, "Paste AI Gateway API key (input hidden): "
	if name == "google" {
		store, prompt = gateway.StoreGeminiKey, "Paste Gemini API key (input hidden): "
	}
	if name == "google" || !gateway.KeychainDisabled() {
		if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stderr.Fd()) {
			return errors.New("an interactive terminal is required to paste an API key")
		}
	}
	dest, err := store(func() ([]byte, error) { return promptKey(prompt) })
	if loginTerminalGone() {
		return errLoginHangup
	}
	if err == nil {
		if name == "google" {
			fmt.Printf("Saved Gemini API key to %s.\n", dest)
		} else {
			fmt.Printf("Saved API key to %s.\n", dest)
		}
	}
	return err
}

func promptKey(prompt string) ([]byte, error) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.Signal(1))
	defer cancel()
	fd := os.Stdin.Fd()
	old, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer func() {
		term.Restore(fd, old)
		if !loginTerminalGone() {
			fmt.Fprintln(os.Stderr)
		}
	}()
	fmt.Fprint(os.Stderr, prompt)
	// This reader belongs to the login command, which exits on cancellation.
	type result struct {
		key []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		key := make([]byte, 0, gateway.MaxKeyBytes)
		overflow := false
		var buf [1]byte
		for {
			if _, err := os.Stdin.Read(buf[:]); err != nil {
				clear(key)
				done <- result{nil, err}
				return
			}
			switch buf[0] {
			case 3, 4, 27:
				clear(key)
				done <- result{nil, context.Canceled}
				return
			case '\r', '\n':
				if overflow {
					clear(key)
					key = nil
				}
				done <- result{key, nil}
				return
			case 8, 127:
				if len(key) > 0 {
					key[len(key)-1] = 0
					key = key[:len(key)-1]
				}
			default:
				if len(key) < cap(key) {
					key = append(key, buf[0])
				} else {
					overflow = true
				}
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-done:
		return r.key, r.err
	}
}
