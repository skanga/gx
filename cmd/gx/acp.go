package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"gx/internal/acp"
	"gx/internal/agent"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

const acpFlags = "--provider --model --permission-mode --ask --auto --full-access --yolo --effort --fast --no-fast --ultrafast --no-ultrafast --log-file --help"

const acpUsage = "gx acp [--permission-mode <mode>|--ask|--auto|--full-access] [--provider <name>] [--model <id>] [--effort <level>] [--fast|--no-fast] [--ultrafast|--no-ultrafast] [--log-file <path>]"
const acpHelp = `gx acp

Start an Agent Client Protocol server over stdio.

Usage:
  ` + acpUsage + `

Options:
  --permission-mode <mode>  Choose ask, auto, or full-access for new sessions
  --ask                     Prompt for actions that need approval
  --auto                    Automatically review unresolved permission requests
  --full-access             Disable gx permission checks
  --yolo                    Alias for --full-access
  --provider <name>         Choose a built-in or configured provider for new sessions
  --model <id>              Set the initial model for new sessions
  --effort <level>          Set the initial reasoning effort
  --fast                    Enable Fast mode on supported models
  --no-fast                 Disable Fast mode
  --ultrafast               Request Ultrafast mode on supported models
  --no-ultrafast            Disable Ultrafast mode
  --log-file <path>         Append ACP diagnostics to a file
  --help                    Show this help`

type editorLaunch struct {
	modelOverride bool
	limits        workspace.ContextLimits
	placement     workspace.ToolPlacement
	directories   profile.DirectoryLaunch
	logFile       *string
}

func parseACPFlags(cli *flag.FlagSet, args []string, launch *editorLaunch) error {
	allowed := strings.Fields(acpFlags)
	for len(args) > 0 {
		word := args[0]
		args = args[1:]
		if word == "--" && len(args) == 0 {
			break
		}
		if word == "--" || !strings.HasPrefix(word, "-") {
			return &usageError{""}
		}
		spelling, value, assigned := strings.Cut(word, "=")
		key := strings.TrimPrefix(strings.TrimPrefix(spelling, "-"), "-")
		switch key {
		case "add-dir", "no-additional-dirs", "tool-placement", "context-limit":
			operand := map[string]string{"add-dir": " <path>", "tool-placement": " <spec>", "context-limit": " <spec>"}[key]
			return &usageError{fmt.Sprintf("unknown flag %s; it goes before the command: gx --%s%s acp", spelling, key, operand)}
		}
		// Keep gx's connection URL and permission-mode aliases available to editors.
		if !slices.Contains(allowed, "--"+key) && key != "base-url" && key != "mode" {
			return unknownFlag(spelling, allowed)
		}
		f := cli.Lookup(key)
		if f != nil {
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
				if assigned {
					return &usageError{spelling + " doesn't take a value"}
				}
				if err := cli.Set(key, "true"); err != nil {
					return err
				}
				continue
			}
		}
		if !assigned {
			if len(args) == 0 {
				return &usageError{spelling + " needs a value"}
			}
			value, args = args[0], args[1:]
		}
		raw := value
		invalid := false
		switch key {
		case "log-file":
			launch.logFile = &value
			continue
		case "model":
			value = strings.Trim(value, " \t\r\n")
			invalid = value == ""
		case "permission-mode", "mode":
			value = strings.ToLower(value)
			if value == "yolo" || value == "full access" {
				value = "full-access"
			}
			invalid = !profile.ValidMode(value)
		case "provider":
			invalid = !profile.ValidProviderName(value)
		}
		if invalid || cli.Set(key, value) != nil {
			return &usageError{fmt.Sprintf("invalid value for %s: %s", spelling, tableText(raw))}
		}
	}
	return nil
}

func editorOptions(storage, mode string, modeOverride bool, effort string, fast, ultra *bool, initial, explicit string, names []string, factory func(string) *provider.Client, launch editorLaunch) acp.Options {
	startup := new(provider.GatewayStartup)
	newClient := func(name string) *provider.Client {
		c := factory(name)
		startup.Attach(c)
		return c
	}
	workspaceClient := func(cwd string) (*provider.Client, error) {
		protocol := initial
		if explicit == "" {
			saved, err := profile.WorkspaceProvider(storage, cwd)
			if err != nil {
				return nil, err
			}
			if saved != "" {
				protocol = saved
			}
		}
		if !profile.ProviderAvailable(storage, names, protocol) {
			return nil, provider.ErrUnknownConfiguredProvider
		}
		return newClient(protocol), nil
	}
	opts := acp.Options{GatewayStartup: startup, LogFile: launch.logFile, Storage: storage, Version: buildVersion(), ProviderNames: profile.OfferedProviders(storage, names), NewProvider: newClient}
	opts.Authenticate = func(ctx context.Context) error {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		c, err := workspaceClient(cwd)
		if err != nil {
			return err
		}
		if err := c.CheckStartupModel(storage); err != nil {
			return err
		}
		if err := c.CheckSelectionAuth(ctx); err != nil {
			if help := c.MissingCredentialHelp(storage); help != "" {
				return errors.New(help)
			}
			return err
		}
		if storage != "" && c.Protocol == "gateway" && c.Connection == nil {
			opts.GatewayStartup.Begin(ctx, c, storage, true)
		}
		initialCatalog := acp.LaunchCatalog(ctx)
		initialCatalog.Start(ctx, newClient(c.Protocol))
		enabled := false
		if ultra != nil {
			enabled = *ultra
		} else {
			enabled, err = profile.UltrafastDefault(storage, cwd)
			if err != nil {
				return err
			}
		}
		if enabled || fast != nil && *fast || effort != "" && effort != "auto" {
			if c.Model == "" {
				c.Model, err = profile.WorkspaceModel(storage, cwd, c.ConnectionID())
				if err != nil {
					return err
				}
			}
			return acp.CheckLaunchCatalog(ctx, func(wait context.Context) error {
				return c.ValidateEditorOptions(wait, effort, fast != nil && *fast, enabled, startup, initialCatalog)
			})
		}
		return nil
	}
	opts.StartingMode = func(hostMode, cwd string) (string, error) {
		if modeOverride {
			return mode, nil
		}
		if hostMode != "" {
			return hostMode, nil
		}
		return profile.WorkspacePermissionMode(storage, cwd)
	}
	opts.Open = func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
		client, err := workspaceClient(cwd)
		if err != nil {
			return nil, err
		}
		w, err := workspace.OpenConfigured(cwd, client.AuthPath, storage, cwd, launch.directories)
		if err != nil {
			return nil, err
		}
		w.ContextLimits.Apply(launch.limits)
		maps.Copy(w.Placement, launch.placement)
		var s *session.Session
		if id == "" {
			s, err = session.Open(storage, w.Root, false)
		} else {
			s, err = session.OpenStoredID(storage, w.Root, id)
			if err != nil {
				return nil, &session.LoadError{Cause: err}
			}
		}
		if err != nil {
			return nil, err
		}
		overridden := provider.OverridesSessionConnection(s.SavedConnection(), explicit)
		if connection := s.SavedConnection(); id != "" && connection != "" && !overridden {
			client, err = provider.RestoreSessionClient(connection, client, names, newClient)
			if err != nil {
				s.Close()
				return nil, err
			}
			if !launch.modelOverride && explicit == "" {
				client.Model = s.SavedModel(connection)
			}
			if err := client.CheckSelectionAuth(ctx); err != nil {
				s.Close()
				return nil, err
			}
		}
		if client.Model == "" && explicit == "" && !launch.modelOverride {
			client.Model = client.SavedModel(s)
		}
		if client.Model == "" {
			client.Model, err = profile.WorkspaceModel(storage, cwd, client.ConnectionID())
		}
		if err == nil {
			if missing := client.MissingModel(storage, client.Model); missing != nil {
				s.Close()
				return nil, missing
			}
		}
		if client.Model == "" && client.Protocol == "google" && client.Connection == nil {
			client.Model = provider.GoogleDefaultModel
		}
		if err == nil && id != "" && client.Protocol == "gateway" && client.Model == "" {
			client.Model = provider.GatewayDefaultModel
		}
		if err == nil && id == "" {
			initialEffort := effort
			if initialEffort == "" {
				initialEffort = w.DefaultEffort
			}
			// Seed the ordinary speed binding. Leave the client's model empty
			// until the editor has checked the catalog for Token Pass coverage.
			initialModel := client.Model
			if initialModel == "" && client.Protocol == "gateway" && client.Connection == nil {
				initialModel = provider.GatewayDefaultModel
			}
			if initialModel != "" || client.Connection != nil {
				err = s.SetModelSpeed(client.SessionConnectionID(), initialModel, initialEffort, fast, nil, profile.FastBinding(client.ConnectionID(), initialModel))
			} else if initialEffort != "" {
				err = s.SetEffort(initialEffort)
			}
		}
		if err == nil && id != "" && !overridden && client.Connection != nil && s.SavedConnection() != client.SessionConnectionID() {
			// Upgrade legacy bindings without persisting a process override.
			savedModel := client.Model
			if launch.modelOverride || explicit != "" {
				savedModel = client.SavedModel(s)
			}
			err = s.SetModel(client.SessionConnectionID(), savedModel)
		}
		var defaultFast bool
		var binding string
		if err == nil {
			defaultFast, binding, err = profile.FastDefault(storage, cwd, client.ConnectionID())
		}
		if err == nil && id == "" {
			var baseline bool
			baseline, err = profile.UltrafastDefault(storage, w.LaunchDirectory)
			if err == nil {
				err = s.InitializeSpeed(defaultFast, binding, baseline)
			}
		}
		if err != nil {
			s.Close()
			return nil, err
		}
		client.TrackGatewayProfile(storage)
		client.Routing = w.Routing.With(client.Routing)
		client.ReasoningEffort = s.ReasoningEffort
		client.FastMode = func() bool { return s.FastMode(nil, defaultFast) }
		a := &agent.Agent{HookSurface: "acp", Profile: storage, Mode: mode, Session: s, Workspace: w, Provider: client}
		a.EditorUltrafastOverride.Store(ultra)
		client.UltrafastMode = a.EditorUltrafastMode
		a.ChildProvider = childProvider(newClient)
		return a, nil
	}
	return opts
}
