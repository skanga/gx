package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"gx/internal/provider"
)

func listModels(ctx context.Context, client *provider.Client, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "ls" {
		args = args[1:]
	}
	asJSON := false
	for _, arg := range args {
		switch arg {
		case "--help", "-h":
			_, err := fmt.Fprintln(out, "gx models [ls] [--json]")
			return err
		case "--json":
			asJSON = true
		default:
			if strings.HasPrefix(arg, "-") {
				return unknownFlag(arg, strings.Fields(completionFlags["models"]))
			}
			return fmt.Errorf("unexpected models argument %q", arg)
		}
	}
	warnProjectSettings("gx:")
	rows, err := client.Models(ctx)
	if err != nil {
		if !asJSON {
			return err
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": "models", "error": err.Error(), "code": "ModelCatalogUnavailable"}); err != nil {
			return err
		}
		return errReported
	}
	if asJSON {
		ids := make([]string, len(rows))
		for i, m := range rows {
			ids[i] = m.ID
			if client.Connection != nil {
				rows[i].Capabilities = nil
			}
		}
		return json.NewEncoder(out).Encode(map[string]any{"kind": "models", "count": len(rows), "shown_count": len(rows), "more_count": 0, "private_models_hidden": client.Connection != nil, "ids": ids, "models": rows})
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintf(out, "[models] no models returned by %s\n", client.Protocol)
		return err
	}
	if _, err = fmt.Fprintf(out, "[models] %d available\n", len(rows)); err != nil {
		return err
	}
	for _, row := range rows {
		if _, err = fmt.Fprintf(out, " - %s · %s\n", tableText(row.ID), row.Source); err != nil {
			return err
		}
	}
	return nil
}
