package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"gx/internal/profile"
	"gx/internal/terminal"
	"gx/internal/upgrade"
)

const upgradeUsage = "gx upgrade [--channel <stable|dev>] [--json]"
const upgradeHelp = `gx upgrade

Upgrade gx on the selected release channel. The update alias accepts the same options.

Usage:
  ` + upgradeUsage + `

Options:
  --channel <stable|dev>  Save the channel for this and future upgrades
  --json                  Print the upgrade result as JSON`

var releaseVersion string
var releaseRevision string
var releaseNumber string

func currentBuild() upgrade.Build {
	revision := releaseRevision
	if revision == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" {
					revision = s.Value
					break
				}
			}
		}
	}
	n, _ := strconv.ParseUint(releaseNumber, 10, 32)
	return upgrade.Build{Channel: buildChannel, Version: strings.TrimPrefix(buildVersion(), "v"), Revision: revision, Number: uint32(n)}
}

func upgradeCommand(ctx context.Context, storage string, args []string, out io.Writer, run func(context.Context, upgrade.Build, string) (upgrade.Result, error)) error {
	asJSON := slices.Contains(args, "--json")
	invalid := func(message string) error {
		failure := &usageError{message + "\nusage: " + upgradeUsage}
		if asJSON {
			err := json.NewEncoder(out).Encode(map[string]string{"kind": "upgrade", "error": "invalid arguments", "code": "InvalidUpgradeArgs"})
			return errors.Join(failure, errReported, err)
		}
		return failure
	}
	channel := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--json" {
			continue
		}
		value, ok := strings.CutPrefix(arg, "--channel=")
		if arg == "--channel" && i+1 < len(args) {
			i++
			value, ok = args[i], true
		}
		if !ok {
			return invalid("gx upgrade: invalid argument " + arg)
		}
		parsed, err := profile.ParseUpdateChannel(value)
		if err != nil {
			return invalid("gx upgrade: invalid value for --channel: " + value)
		}
		channel = parsed
	}
	current := currentBuild()
	var err error
	if channel != "" {
		_, err = profile.SetUpdateChannel(storage, channel)
	} else {
		channel, err = profile.SavedUpdateChannel(storage)
		if channel == "" {
			channel = current.Channel
		}
	}
	if err == nil {
		var result upgrade.Result
		result, err = run(ctx, current, channel)
		if err == nil {
			latest := result.Latest
			status := "up_to_date"
			if result.Changed {
				status = "upgraded"
			}
			if asJSON {
				snapshot := map[string]string{"kind": "upgrade", "current": current.Version, "latest": latest.Version, "status": status}
				if current.Channel != "stable" || channel != "stable" {
					snapshot["channel"], snapshot["current_channel"], snapshot["current_revision"], snapshot["latest_revision"] = channel, current.Channel, current.Revision, latest.Revision
				}
				return json.NewEncoder(out).Encode(snapshot)
			}
			display := current
			if result.Changed {
				display = latest
			}
			label := "v" + display.Version
			if display.Channel == "dev" && display.Revision != "" {
				label = "dev " + display.Revision[:min(12, len(display.Revision))] + " (" + label + ")"
			}
			if result.Changed {
				_, err = fmt.Fprintln(out, "upgraded to", label)
			} else {
				_, err = fmt.Fprintf(out, "gx is already up to date (%s)\n", label)
			}
			return err
		}
	}
	if asJSON {
		writeErr := json.NewEncoder(out).Encode(map[string]string{"kind": "upgrade", "error": err.Error()})
		return errors.Join(errReported, writeErr)
	}
	return err
}

// Returning the request from run releases provider and session leases before exec.
type upgradeRestart struct {
	exe   string
	flags []string
	roots terminal.RelaunchRequest
	token string
}

func (*upgradeRestart) Error() string { return "restart gx for update" }

func (r *upgradeRestart) exec() error {
	roots, err := json.Marshal(r.roots)
	if err != nil {
		return err
	}
	args := append([]string{r.exe, "--upgrade-relaunch", "--upgrade-roots=" + string(roots)}, r.flags...)
	if id := r.roots.Members[0].ID; id != "" {
		args = append(args, "--resume="+id)
	}
	env := os.Environ()
	if r.token != "" {
		env = append(env, "OSC7577_TOKEN="+r.token)
	}
	return syscall.Exec(r.exe, args, env)
}
