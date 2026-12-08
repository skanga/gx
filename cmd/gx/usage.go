package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/provider"
)

func usageCommand(ctx context.Context, storage, selected string, args []string, out io.Writer) error {
	period := "month"
	asJSON := slices.Contains(args, "--json")
	invalid := func(message string) error {
		problem := &usageError{"usage: gx usage [--period <today|7d|month>] [--json]"}
		if asJSON {
			if err := json.NewEncoder(out).Encode(map[string]string{"kind": "usage", "error": message, "code": "InvalidUsageArgs"}); err != nil {
				return err
			}
			return errors.Join(errReported, problem)
		}
		return problem
	}
	for i := 0; i < len(args); i++ {
		opt, value, inline := strings.Cut(args[i], "=")
		switch opt {
		case "--json":
			if inline {
				return invalid("invalid arguments")
			}
		case "--period":
			if !inline {
				i++
				if i == len(args) {
					return invalid("invalid arguments")
				}
				value = args[i]
				if value == "--json" {
					asJSON = slices.Contains(args[i+1:], "--json")
				}
			}
			if value != "today" && value != "7d" && value != "month" {
				return invalid("invalid arguments")
			}
			period = value
		default:
			if strings.HasPrefix(opt, "-") {
				return invalid("unknown flag " + gateway.SafeLine(opt))
			}
			return invalid("invalid arguments")
		}
	}
	if selected == "" {
		var err error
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
	var err error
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
