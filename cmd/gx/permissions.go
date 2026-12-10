package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"gx/internal/gateway"
	"gx/internal/profile"
)

const permissionsUsage = "gx permissions [--json]"
const permissionsHelp = permissionsUsage + `

Show the effective permission mode, configured rules, and session grants.
Use --json for machine-readable output.

  ask          Ask before sensitive tool calls
  auto         Apply rules, then review unresolved sensitive calls
  full-access  Disable gx permission checks

In an interactive session, use /permissions to change the mode and /allowlist to manage persistent allow rules.`

// Permission inspection reports the configured state, independently of agent launch overrides.
func permissionLaunchFlags(cli *flag.FlagSet, fast, ultra, strict *bool) error {
	var flags []string
	cli.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mode", "ask", "auto", "yolo", "full-access":
			flags = append(flags, "permission-mode")
		default:
			flags = append(flags, f.Name)
		}
	})
	usage := func(key string) error {
		return &usageError{"agent-run flags such as --" + key + " apply to a session and to gx ask, gx pr, gx issue, and gx acp"}
	}
	for _, key := range []string{"permission-mode", "provider", "model", "effort"} {
		if slices.Contains(flags, key) {
			return usage(key)
		}
	}
	toggle := func(key string, enabled bool) error {
		if !enabled {
			key = "no-" + key
		}
		return usage(key)
	}
	if fast != nil {
		return toggle("fast", *fast)
	}
	if ultra != nil {
		return toggle("ultrafast", *ultra)
	}
	if slices.Contains(flags, "provider-order") {
		return usage("provider-order")
	}
	if strict != nil {
		return toggle("provider-strict", *strict)
	}
	return nil
}

func showPermissions(asJSON bool, mode, storage string, out io.Writer) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	warnSettings("gx:", storage)
	repo, err := filepath.EvalSymlinks(repositoryRoot(cwd))
	if err != nil {
		return err
	}
	rules, err := profile.EffectivePermissionRules(storage, repo)
	if err != nil {
		return err
	}
	if !asJSON {
		if _, err = fmt.Fprintf(out, "[permissions] mode=%s\n", mode); err != nil {
			return err
		}
		if len(rules) == 0 {
			_, err = fmt.Fprintln(out, "[permissions] configured rules: (none)")
		} else {
			_, err = fmt.Fprintln(out, "[permissions] configured rules:")
			for _, r := range rules {
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(out, " - %s %s -> %s\n", r.Action, gateway.SafeLine(r.Permission), gateway.SafeLine(r.Pattern))
			}
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "[permissions] session grants: (none)")
		return err
	}
	if rules == nil {
		rules = []profile.Rule{}
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"kind": "permissions", "mode": mode, "grant_count": 0, "grant_scope": "session",
		"runtime_grants_available": false, "rules_scope": "persistent_config", "rules": rules, "grants": []string{},
	})
}
