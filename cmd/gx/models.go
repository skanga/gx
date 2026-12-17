package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/provider"
)

const modelsUsage = "gx models [ls] [--json]"
const modelsHelp = `gx models

List available models

Usage:
  ` + modelsUsage + `

Commands:
  ls  List available models (default)

Options:
  --json  Emit machine-readable JSON instead of text`

func listModels(ctx context.Context, storage string, client *provider.Client, connections []profile.ModProvider, asJSON bool, out io.Writer) error {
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
	catalogName := client.Protocol
	if client.Connection != nil {
		catalogName = "configured provider"
	} else {
		switch client.Protocol {
		case "codex":
			catalogName = "Codex subscription"
		case "grok":
			catalogName = "Grok subscription"
		case "google":
			catalogName = "Google"
		}
	}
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
		if client.Connection != nil {
			var warning string
			rows, warning, err = client.ListConfiguredModels(ctx)
			if warning != "" {
				fmt.Fprintln(os.Stderr, "gx models:", warning)
			}
			notice = provider.ConfiguredModelsExplanation
		} else if client.Protocol == "google" {
			rows, hidden, err = client.ListGoogleModels(ctx)
			if hidden {
				notice = gateway.PublicCatalogNotice
			}
		} else if client.Protocol == "codex" {
			rows, err = client.ListCodexModels(ctx)
		} else {
			rows, err = client.Models(ctx)
		}
		ids = make([]string, len(rows))
		for i, m := range rows {
			ids[i] = m.ID
			if client.Connection == nil && (client.Protocol == "codex" || client.Protocol == "grok") {
				rows[i].Source = catalogName
				rows[i].Capabilities = nil
			} else if client.Connection != nil {
				rows[i].Capabilities = nil
			}
		}
		details = rows
		if client.Protocol == "google" && client.Connection == nil {
			type googleModel struct {
				gateway.CatalogEntry
				Source string `json:"source"`
			}
			models := make([]googleModel, len(rows))
			for i, row := range rows {
				rows[i].Source = catalogName
				models[i] = googleModel{CatalogEntry: gateway.CatalogEntry{ID: row.ID, Name: row.DisplayName, Efforts: row.Efforts, Fast: row.Fast, Ultrafast: row.Ultrafast}, Source: catalogName}
			}
			details = models
		}
	}
	if err != nil {
		code, message := "ModelCatalogUnavailable", err.Error()
		var failure gateway.CatalogError
		if errors.As(err, &failure) {
			code = string(failure)
			if client.Protocol != "gateway" && client.Connection == nil {
				message = failure.Message("the model provider")
			}
		}
		if !asJSON {
			fmt.Fprintln(os.Stderr, "gx models:", message)
			return errReported
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": "models", "error": message, "code": code}); err != nil {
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
		_, err = fmt.Fprintf(out, "[models] no models returned by %s\n", catalogName)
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
