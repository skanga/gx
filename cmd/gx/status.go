package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"gx/internal/acp"
	"gx/internal/mcp"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/workspace"
)

const statusUsage = "gx status [--json]"

const creditsUsage = "gx credits [--json]"

const creditsHelp = `gx credits

Show the AI Gateway credit balance

Usage:
  ` + creditsUsage + `

Options:
  --json  Emit machine-readable JSON instead of text`

func validateDiagnosticArgs(verb string, args []string) error {
	usage := statusUsage
	flags := []string{"--json"}
	switch verb {
	case "models":
		usage = modelsUsage
		if len(args) > 0 && args[0] == "ls" {
			args = args[1:]
		}
	case "credits":
		usage = creditsUsage
	case "doctor":
		usage = doctorUsage
		flags = append(flags, "--fix", "--deep")
	case "permissions":
		usage = permissionsUsage
	}
	options, err := parseCommandArgs(args, flags)
	if err == nil && len(options.words) != 0 {
		err = errors.New("invalid arguments")
	}
	if err != nil {
		_, asJSON := options.values["--json"]
		return sessionUsageFailure(os.Stdout, asJSON, verb, "InvalidLocalSurfaceArgs", usage, err)
	}
	return nil
}

func statusText(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch {
		case !unicode.IsControl(r):
			b.WriteRune(r)
		case r < 128:
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}

func diagnosticAuth(client *provider.Client, auth provider.AuthStatus, missingHome bool) provider.AuthStatus {
	if missingHome && client.Protocol == "gateway" && auth.Source == "unavailable" {
		auth.Source = "missing"
		auth.Help = "gx could not read the stored API key from profile file. A key may be saved but unreadable. Set GX_TRACE_LOG for the failing step, or set AI_GATEWAY_API_KEY."
	}
	return auth
}

func showStatus(storage, mode, effort string, ultra *bool, client *provider.Client, newClient func(string) *provider.Client, modelFlag, asJSON, missingHome bool, out io.Writer) error {
	cwd, err := canonicalLaunchDirectory()
	if err != nil {
		return err
	}
	w, err := workspace.OpenConfigured(repositoryRoot(cwd), client.AuthPath, storage, cwd, profile.DirectoryLaunch{})
	if err != nil {
		return err
	}
	warnSettings("gx:", storage)
	for _, warning := range w.SettingsWarnings {
		fmt.Fprintln(os.Stderr, "gx:", warning)
	}
	model := client.Model
	if model == "" {
		model, err = profile.Model(storage, client.ConnectionID())
		if err != nil {
			return err
		}
	}
	if err := client.MissingModel(storage, model); err != nil {
		return err
	}
	data := map[string]any{"kind": "status"}
	var text strings.Builder
	field := func(key string, value any) {
		data[key] = value
		fmt.Fprintf(&text, "[status] %s=%s\n", key, statusText(fmt.Sprint(value)))
	}
	origin := "default"
	switch {
	case modelFlag && client.Model != "":
		origin = "--model"
	case client.Model != "":
		origin = "GX_MODEL"
	case model != "":
		origin = "settings"
	}
	model = diagnosticModel(client, model)
	field("model", model)
	field("model_origin", origin)
	if effort == "" {
		effort = w.DefaultEffort
	}
	if effort == "" {
		effort = "auto"
	}
	field("effort", effort)
	connection := client.Status(newClient)
	if connection.Name != "" {
		field("model_source", connection.Name)
	}
	if connection.Endpoint != "" {
		field("provider_endpoint", connection.Endpoint)
	}
	build := currentBuild()
	channel, err := profile.SavedUpdateChannel(storage)
	if err != nil {
		return err
	}
	if channel == "" {
		channel = buildChannel
	}
	field("update_channel", channel)
	field("build_channel", buildChannel)
	field("build_revision", build.Revision[:min(12, len(build.Revision))])
	auth := connection.Auth
	if auth.Source == "missing" {
		if help := client.MissingCredentialHelp(storage); help != "" {
			auth.Help = help
		}
	}
	auth = diagnosticAuth(client, auth, missingHome)
	field("auth", auth.Source)
	if connection.Name != "" {
		field("connected_providers", connection.ConnectedLabel)
		data["connected_providers"] = connection.Connected
	}
	field("auth_refreshable", auth.Refreshable)
	if auth.Expired {
		field("auth_expired", true)
	}
	if auth.Help != "" {
		field("auth_help", auth.Help)
	}
	if auth.Team != "" {
		field("team", auth.Team)
	}
	field("permission_mode", mode)
	data["mode"] = mode
	data["modes"] = profile.ModeChoices()
	data["commands"] = acp.AvailableCommands()
	field("workspace", w.LaunchDirectory)
	if inventory, err := profile.LoadHooks(storage, w.LaunchDirectory); !missingHome && err == nil {
		summary := summarizeHooks(inventory)
		data["hooks"] = summary
		fmt.Fprintf(&text, "[status] hooks=%s\n", summary.statusText())
	} else {
		data["hooks"] = nil
		text.WriteString("[status] hooks=unavailable\n")
	}
	if !missingHome {
		field("gx_home", storage)
	}
	field("history_turns", 0)
	field("session_permission_grants", 0)
	field("agent_step_limit", w.MaxAgentSteps)
	requested, err := profile.UltrafastDefault(storage, w.LaunchDirectory)
	if err != nil {
		return err
	}
	override, err := launchUltrafast(ultra)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gx: config user: invalid_ultrafast_mode_override;", err)
	}
	if override != nil {
		requested = *override
	}
	field("ultrafast_requested", requested)
	health := mcp.LocalHealth(storage, cwd)
	data["mcp"] = health
	if asJSON {
		return json.NewEncoder(out).Encode(data)
	}
	fmt.Fprintf(&text, "[status] mcp_connection_check=%s\n[status] mcp_servers=%d mcp_configuration_issues=%d\n", health.ConnectionCheck, len(health.Servers), len(health.Issues))
	for _, server := range health.Servers {
		admission := "not_applicable"
		if server.Admission != nil {
			admission = *server.Admission
		}
		fmt.Fprintf(&text, "[status] mcp_server=%s source=%s scope=%s admission=%s transport=%s connection=%s authentication=%s\n", statusText(server.Name), server.Source, server.Scope, admission, server.Transport, server.Connection, server.Authentication)
	}
	for _, issue := range health.Issues {
		fmt.Fprintf(&text, "[status] mcp_configuration_issue=%s\n", statusText(issue))
	}
	if health.InspectionError != nil {
		fmt.Fprintf(&text, "[status] mcp_inspection_error=%s\n", statusText(*health.InspectionError))
	}
	_, err = io.WriteString(out, text.String())
	return err
}

func diagnosticModel(client *provider.Client, model string) string {
	if model == "" && client.Connection == nil {
		switch client.Protocol {
		case "gateway":
			model = provider.GatewayDefaultModel
		case "google":
			model = provider.GoogleDefaultModel
		}
	}
	return model
}
