package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/provider"
)

const usageSyntax = "gx usage [--period <today|7d|month>] [--json]"

const usageHelp = `gx usage

Show your provider's usage and spend

Usage:
  ` + usageSyntax + `

Options:
  --period <today|7d|month>  Select the period, in UTC days (default: month)
  --json                     Emit machine-readable JSON instead of text

AI Gateway reports spending for the signed-in team or API key.
Codex reports your ChatGPT plan's limits and activity. Grok reports your plan's allowance and credits.
Completed days are cached in the gx profile and refreshed once per UTC day.`

func usageCommand(ctx context.Context, storage, selected string, args []string, out io.Writer) error {
	options, err := parseCommandArgs(args, []string{"--period", "--json"})
	_, asJSON := options.values["--json"]
	if err == nil && len(options.words) > 0 {
		err = errors.New("invalid arguments")
	}
	if err != nil {
		return sessionUsageFailure(out, asJSON, "usage", "InvalidUsageArgs", usageSyntax, err)
	}
	period, ok := options.values["--period"]
	if !ok {
		period = "month"
	}
	if selected == "" {
		selected, err = profile.SelectedProvider(storage)
		if err != nil {
			return err
		}
	}
	var report gateway.UsageReport
	if selected == "codex" {
		c := provider.Client{Protocol: "codex", AuthPath: filepath.Join(storage, "codex-auth.json")}
		report = c.SubscriptionUsage(ctx, period, nil)
	} else if selected == "grok" {
		report = gateway.FetchGrokUsage(ctx, storage, period, nil)
	} else {
		report = gateway.FetchUsage(ctx, period, selected, nil)
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(report)
	} else {
		_, err = fmt.Fprint(out, report.Text())
	}
	if err != nil {
		return err
	}
	if report.Status != "ready" {
		return errReported
	}
	return nil
}
