package main

import (
	"encoding/json"
	"fmt"
	"gx/internal/gateway"
	"gx/internal/profile"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func showPermissions(args []string, mode, storage string, out io.Writer) error {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") && arg != "--json" {
			return unknownFlag(arg, strings.Fields(completionFlags["permissions"]))
		}
	}
	if len(args) > 1 || len(args) == 1 && args[0] != "--json" {
		return fmt.Errorf("usage: gx permissions [--json]")
	}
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
	if len(args) == 0 {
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
