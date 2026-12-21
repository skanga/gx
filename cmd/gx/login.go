package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/term"
	"gx/internal/gateway"
	"gx/internal/googleauth"
	"gx/internal/mcp"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/terminal"
)

func loginGrok(ctx context.Context) error {
	return gateway.GrokLogin(ctx, func(link string) {
		fmt.Fprintln(os.Stdout, "Open this URL to sign in with Grok:")
		fmt.Fprintln(os.Stdout, link)
		fmt.Fprintln(os.Stdout, "\nWaiting for browser authorization...")
		fmt.Fprintln(os.Stdout, "Paste the code shown by xAI and press enter if the browser doesn't return.")
		if os.Getenv("GX_NO_OPEN_BROWSER") == "" {
			mcp.OpenBrowser(ctx, link)
		}
	}, terminal.NewLimitedPromptReader(os.Stdin, 4096))
}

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

func loginCommand(command []string, storage, fallback string, newClient func(string) *provider.Client) error {
	var notice string
	activate := func(ctx context.Context, protocol string) error {
		target := newClient(protocol)
		if protocol == "codex" {
			target.BaseURL, target.APIKey = "", ""
		}
		if protocol == "google" {
			target.GoogleCredentialSource = profile.GoogleSubscription
		}
		var err error
		notice, err = activateLogin(ctx, storage, fallback, target)
		return err
	}
	handled, err := gatewayLogin(command, storage, activate)
	if handled || err != nil {
		if err == nil && notice != "" {
			fmt.Println(notice)
		}
		return err
	}
	client := newClient("codex")
	if command[0] == "logout" {
		result, err := client.Logout()
		reportSubscriptionLogout("Codex", result, err)
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := client.Login(ctx, func(s string) { fmt.Fprintln(os.Stdout, s) }); err != nil {
		return err
	}
	if err := activate(ctx, "codex"); err != nil {
		return err
	}
	fmt.Println("Signed in with Codex.")
	if notice != "" {
		fmt.Println(notice)
	}
	return nil
}

// Interactive login offers a picker. Scripts and bare logout default to Vercel.
func gatewayLogin(command []string, storage string, activate func(context.Context, string) error) (bool, error) {
	verb, args := command[0], command[1:]
	option, usage := "--api-key", loginUsage
	if verb == "logout" {
		option, usage = "--disconnect", logoutUsage
	}
	options, err := parseCommandArgs(args, []string{option})
	if err != nil {
		return true, reportLoginUsage("gx " + verb + ": " + err.Error() + "\nusage: " + usage)
	}
	name := "vercel"
	if len(options.words) > 1 {
		return true, reportLoginUsage("usage: " + usage)
	}
	if len(options.words) == 1 {
		name = strings.ToLower(options.words[0])
		switch name {
		case "gateway", "ai-gateway":
			name = "vercel"
		case "google":
			if !profile.ProfileExperimentEnabled(storage, "google") {
				return true, reportLoginUsage("usage: " + usage)
			}
		case "vercel", "codex", "grok", "copilot", "anthropic":
		default:
			return true, reportLoginUsage("usage: " + usage)
		}
	}
	if verb == "login" {
		if _, key := options.values["--api-key"]; key {
			if name != "vercel" && name != "google" {
				return true, reportLoginUsage("gx login: --api-key works only with vercel or google")
			}
			return true, pasteLoginKey(name)
		}
		if len(options.words) == 0 && term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) {
			ctx, stop := askContext()
			defer stop()
			names := profile.OfferedProviders(storage, []string{"gateway", "google", "codex", "grok", "copilot", "anthropic"})
			names[0] = "vercel"
			i, err := pickLoginKeys(ctx, "Select a provider to sign in to:", names, 0)
			if errors.Is(err, errLoginSelectionCancelled) {
				fmt.Fprintln(os.Stderr, "gx login: no provider selected")
				return true, errReported
			}
			if err != nil {
				return true, err
			}
			name = names[i]
		}
	}
	if _, disconnect := options.values["--disconnect"]; disconnect {
		if name != "google" {
			return true, reportLoginUsage("gx logout: --disconnect works only with google")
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
	if name == "anthropic" {
		if verb == "logout" {
			return true, errors.New("run claude auth logout to sign out of the shared Claude Code account")
		}
		ctx, stop := askContext()
		defer stop()
		cmd := exec.CommandContext(ctx, "claude", "auth", "login", "--claudeai")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return true, fmt.Errorf("Claude Code login failed: %w", err)
		}
		return true, activate(ctx, name)
	}
	if name == "copilot" {
		if verb == "logout" {
			return true, errors.New("run /logout inside GitHub Copilot CLI to sign out of its shared account")
		}
		ctx, stop := askContext()
		defer stop()
		cmd := exec.CommandContext(ctx, "copilot", "login")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return true, fmt.Errorf("GitHub Copilot CLI login failed: %w", err)
		}
		return true, activate(ctx, "copilot")
	}
	if name == "codex" {
		return false, nil
	}
	if verb == "login" && name == "grok" {
		ctx, stop := askContext()
		defer stop()
		err := watchLoginTerminal(ctx, func(ctx context.Context) error {
			err := loginGrok(ctx)
			if err == nil {
				err = activate(ctx, "grok")
			}
			if err == nil {
				fmt.Println("Signed in with Grok.")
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
	if verb == "logout" && name == "grok" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		result, err := gateway.GrokLogout(ctx)
		reportSubscriptionLogout("Grok", result, err)
		return true, err
	}
	if name == "google" {
		if verb == "login" {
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
		}
		message, err := googleauth.Logout(context.Background())
		if err == nil {
			fmt.Println(message)
		}
		return true, err
	}
	if verb == "logout" {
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.Signal(1))
	defer stop()
	err = gateway.DeviceLogin(ctx, func(page, code string) { fmt.Printf("Open %s and verify code %s.\n", page, code) }, pickLoginTeam)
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

func reportLoginUsage(message string) error {
	fmt.Fprintln(os.Stderr, message)
	return errors.Join(errReported, &usageError{message})
}

func reportSubscriptionLogout(name string, result gateway.LogoutResult, err error) {
	message, warning := result.SubscriptionMessages(name)
	if err == nil || result.Deleted {
		fmt.Println(message)
	}
	if warning != "" {
		fmt.Fprintln(os.Stderr, "gx logout:", warning)
	}
}

func pasteLoginKey(name string) error {
	command := "gx login"
	store, prompt := gateway.StoreKey, "Paste AI Gateway API key (input hidden): "
	if name == "google" {
		command = "gx login google"
		store, prompt = gateway.StoreGeminiKey, "Paste Gemini API key (input hidden): "
	} else if gateway.KeychainDisabled() {
		fmt.Fprintln(os.Stderr, command+": stored API keys are disabled by GX_DISABLE_KEYCHAIN")
		return errReported
	}
	if loginTerminalGone() {
		return errTerminalHangup
	}
	if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stderr.Fd()) {
		fmt.Fprintln(os.Stderr, command+": an interactive terminal is required to paste an API key")
		return errReported
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var dest string
	err := watchLoginTerminal(ctx, func(ctx context.Context) error {
		var err error
		dest, err = store(ctx, func() ([]byte, error) { return promptKey(ctx, prompt) })
		return err
	})
	if errors.Is(err, errTerminalHangup) {
		return err
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, command+": API key was not saved")
		return errReported
	}
	if name == "google" {
		fmt.Printf("Saved Gemini API key to %s.\n", dest)
	} else {
		fmt.Printf("Saved API key to %s.\n", dest)
	}
	return nil
}

func promptKey(ctx context.Context, prompt string) ([]byte, error) {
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
	done := make(chan result)
	go func() {
		key, err := readMaskedKey(os.Stdin, os.Stderr)
		select {
		case done <- result{key, err}:
		case <-ctx.Done():
			clear(key)
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-done:
		return r.key, r.err
	}
}

func readMaskedKey(input io.Reader, mask io.Writer) ([]byte, error) {
	key := make([]byte, 0, gateway.MaxKeyBytes)
	var b [1]byte
	for len(key) < cap(key) {
		if _, err := io.ReadFull(input, b[:]); err != nil {
			clear(key)
			return nil, err
		}
		var feedback string
		switch b[0] {
		case 3, 4, 27:
			clear(key)
			return nil, context.Canceled
		case '\r', '\n':
			if len(key) > 0 {
				return key, nil
			}
		case 8, 127:
			if len(key) > 0 {
				key[len(key)-1] = 0
				key = key[:len(key)-1]
				feedback = "\b \b"
			}
		default:
			if b[0] >= ' ' && b[0] <= '~' {
				key = append(key, b[0])
				feedback = "•"
			}
		}
		if feedback != "" {
			if _, err := io.WriteString(mask, feedback); err != nil {
				clear(key)
				return nil, err
			}
		}
	}
	clear(key)
	return nil, errors.New("API key is too long")
}
