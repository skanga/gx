package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"gx/internal/profile"
	"gx/internal/provider"
)

func listModels(ctx context.Context, client *provider.Client, connections []profile.ModProvider, args []string, out io.Writer) error {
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
	type connectionModels struct {
		Name   string   `json:"name"`
		Source string   `json:"source"`
		Mod    *string  `json:"mod"`
		IDs    []string `json:"ids"`
	}
	var other []connectionModels
	for _, connection := range connections {
		if connection.Name == client.Protocol || connection.Name == "chat" || connection.Name == "codex" {
			continue
		}
		section := connectionModels{Name: connection.Name, Source: "settings", IDs: make([]string, 0, len(connection.Models))}
		if connection.ModName != "" {
			section.Mod = &connection.ModName
			section.Source = "mod"
		}
		for _, m := range connection.Models {
			section.IDs = append(section.IDs, m.ID)
		}
		other = append(other, section)
	}
	if asJSON {
		ids := make([]string, len(rows))
		for i, m := range rows {
			ids[i] = m.ID
			if client.Connection != nil {
				rows[i].Capabilities = nil
			}
		}
		snapshot := map[string]any{"kind": "models", "count": len(rows), "shown_count": len(rows), "more_count": 0, "private_models_hidden": client.Connection != nil, "ids": ids, "models": rows}
		if len(other) > 0 {
			snapshot["connections"] = other
		}
		return json.NewEncoder(out).Encode(snapshot)
	}
	if len(rows) == 0 {
		_, err = fmt.Fprintf(out, "[models] no models returned by %s\n", client.Protocol)
	} else {
		_, err = fmt.Fprintf(out, "[models] %d available\n", len(rows))
	}
	if err != nil {
		return err
	}
	for _, row := range rows {
		if _, err = fmt.Fprintf(out, " - %s · %s\n", tableText(row.ID), row.Source); err != nil {
			return err
		}
	}
	for _, section := range other {
		label := section.Source
		if section.Mod != nil {
			label += " " + tableText(*section.Mod)
		}
		count := "no models declared"
		if len(section.IDs) > 0 {
			count = fmt.Sprintf("%d declared", len(section.IDs))
		}
		if _, err := fmt.Fprintf(out, "[models] %s (%s): %s\n", tableText(section.Name), label, count); err != nil {
			return err
		}
		for _, id := range section.IDs {
			if _, err := fmt.Fprintf(out, " - %s\n", tableText(id)); err != nil {
				return err
			}
		}
	}
	if len(other) > 0 {
		_, err := fmt.Fprintln(out, "[models] use one with gx provider <name> or /provider")
		return err
	}
	return nil
}
