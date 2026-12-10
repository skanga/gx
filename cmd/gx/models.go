package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/provider"
)

func listModels(ctx context.Context, storage string, client *provider.Client, connections []profile.ModProvider, args []string, out io.Writer) error {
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
	if err := client.CheckStartupModel(storage); err != nil {
		return err
	}
	warnSettings("gx:", storage)
	var ids []string
	var details any
	var rows []provider.CatalogModel
	var err error
	notice := ""
	hidden := client.Connection != nil
	if client.Protocol == "gateway" {
		var catalog gateway.Catalog
		catalog, err = gateway.FetchCatalog(ctx)
		ids = make([]string, len(catalog.Entries))
		for i, entry := range catalog.Entries {
			ids[i] = entry.ID
		}
		if len(ids) > 0 {
			details = catalog.Entries
		}
		notice = catalog.PublicNotice
		hidden = notice != ""
	} else {
		rows, err = client.Models(ctx)
		ids = make([]string, len(rows))
		for i, m := range rows {
			ids[i] = m.ID
			if client.Connection != nil {
				rows[i].Capabilities = nil
			}
		}
		details = rows
	}
	if err != nil {
		if !asJSON {
			return err
		}
		code := "ModelCatalogUnavailable"
		var failure gateway.CatalogError
		if errors.As(err, &failure) {
			code = string(failure)
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": "models", "error": err.Error(), "code": code}); err != nil {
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
		snapshot := map[string]any{"kind": "models", "count": len(ids), "shown_count": len(ids), "more_count": 0, "private_models_hidden": hidden, "ids": ids}
		if details != nil {
			snapshot["models"] = details
		}
		if len(other) > 0 {
			snapshot["connections"] = other
		}
		return json.NewEncoder(out).Encode(snapshot)
	}
	if len(ids) == 0 {
		_, err = fmt.Fprintf(out, "[models] no models returned by %s\n", client.Protocol)
	} else {
		_, err = fmt.Fprintf(out, "[models] %d available\n", len(ids))
	}
	if err != nil {
		return err
	}
	for i, id := range ids {
		label := gateway.SafeLine(id)
		if client.Protocol != "gateway" {
			label += " · " + rows[i].Source
		}
		if _, err = fmt.Fprintf(out, " - %s\n", label); err != nil {
			return err
		}
	}
	if notice != "" {
		if _, err := fmt.Fprintln(out, "[models] "+notice); err != nil {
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
