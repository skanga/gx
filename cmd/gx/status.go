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

func validateDiagnosticArgs(verb string, args []string) error {
	usage := statusUsage
	flags := []string{"--json"}
	switch verb {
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

func showStatus(storage, mode, effort string, ultra *bool, client *provider.Client, newClient func(string) *provider.Client, modelFlag, asJSON bool, out io.Writer) error {
	cwd, err := os.Getwd()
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
	if model == "" && client.Connection == nil {
		switch client.Protocol {
		case "gateway":
			model = provider.GatewayDefaultModel
		case "google":
			model = provider.GoogleDefaultModel
		}
	}
	field("model", model)
	field("model_origin", origin)
	if effort == "" {
		effort = w.DefaultEffort
	}
	if effort == "" {
		effort = "auto"
	}
	field("effort", effort)
	source := client.Protocol
	if client.Connection == nil {
		switch client.Protocol {
		case "codex":
			source = "Codex subscription"
		case "grok":
			source = "Grok subscription"
		case "google":
			source = "Google"
		case "gateway":
			source = ""
		}
	}
	if source != "" {
		field("model_source", source)
	}
	if client.Connection != nil {
		field("provider_endpoint", client.Connection.DeclaredEndpoint())
	} else if client.Protocol == "chat" {
		if endpoint := client.EndpointOrigin(); endpoint != "" {
			field("provider_endpoint", endpoint)
		}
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
	auth, connected, display := statusConnections(client, newClient)
	field("auth", auth.Source)
	if display == "" {
		display = "none"
	}
	field("connected_providers", display)
	data["connected_providers"] = connected
	field("auth_refreshable", auth.Refreshable)
	if auth.Expired {
		field("auth_expired", true)
	}
	if auth.Help != "" {
		field("auth_help", auth.Help)
	}
	field("permission_mode", mode)
	data["mode"] = mode
	data["modes"] = profile.ModeChoices()
	data["commands"] = acp.AvailableCommands()
	field("workspace", w.Root)
	if inventory, err := profile.LoadHooks(storage, w.LaunchDirectory); err == nil {
		summary := summarizeHooks(inventory)
		data["hooks"] = summary
		fmt.Fprintf(&text, "[status] hooks=%s\n", summary.statusText())
	} else {
		data["hooks"] = nil
		text.WriteString("[status] hooks=unavailable\n")
	}
	field("gx_home", storage)
	field("history_turns", 0)
	field("session_permission_grants", 0)
	field("agent_step_limit", w.MaxAgentSteps)
	requested, err := profile.UltrafastDefault(storage, w.Root)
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

// statusConnections inspects the local credential stores without running
// credential helpers or fetching a catalog.
func statusConnections(client *provider.Client, newClient func(string) *provider.Client) (provider.AuthStatus, []string, string) {
	connected := []string{}
	if c := client.Connection; c != nil {
		auth := provider.AuthStatus{Source: "configured provider"}
		for _, header := range c.Sends {
			if header.Header == "Authorization" && strings.TrimSpace(os.Getenv(header.Env)) == "" {
				auth = provider.AuthStatus{Source: "missing", Help: "The configured provider credential is unavailable. Check the connection's auth in ~/.gx/settings.json; no other provider was selected."}
				break
			}
		}
		var labels []string
		if auth.Help == "" {
			connected = append(connected, c.Name)
			labels = append(labels, c.Name)
		}
		for _, account := range []struct{ id, label string }{{"codex", "Codex"}, {"grok", "Grok"}, {"google", "Google"}} {
			// Environment keys for other providers do not connect this session.
			other := newClient(account.id)
			other.APIKey = ""
			state := other.LocalAuth()
			if state.Refreshable || state.Source == "stored API key" {
				connected = append(connected, account.id)
				labels = append(labels, account.label)
			}
		}
		return auth, connected, strings.Join(labels, ", ")
	}
	auth := client.LocalAuth()
	for _, protocol := range []string{"chat", "codex", "gateway", "google", "grok"} {
		state := auth
		if protocol != client.Protocol {
			state = newClient(protocol).LocalAuth()
		}
		if state.Source == "API key" || state.Source == "stored API key" || state.Source == "Vercel OIDC" || state.Refreshable {
			connected = append(connected, protocol)
		}
	}
	return auth, connected, strings.Join(connected, ", ")
}
