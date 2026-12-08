package main

import (
	"context"
	"os"

	"gx/internal/acp"
	"gx/internal/agent"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

const acpHelp = "gx acp [--provider name] [--model id] [--permission-mode mode] [--effort level] [--fast|--no-fast] [--ultrafast|--no-ultrafast] [--log-file <path>]\nStart an Agent Client Protocol server over stdio.\nUse --ask, --auto, --full-access, or --yolo to choose a permission mode.\nUse --log-file <path> to append diagnostics."

func runACP(logFile *string, storage, mode string, modeOverride bool, effort string, fast, ultra *bool, initial, explicit string, names []string, newClient func(string) *provider.Client, limits workspace.ContextLimits) error {
	opts := editorOptions(storage, mode, modeOverride, effort, fast, ultra, initial, explicit, names, newClient, limits)
	opts.LogFile = logFile
	return acp.Serve(context.Background(), os.Stdin, os.Stdout, opts)
}

func editorOptions(storage, mode string, modeOverride bool, effort string, fast, ultra *bool, initial, explicit string, names []string, newClient func(string) *provider.Client, limits workspace.ContextLimits) acp.Options {
	opts := acp.Options{Storage: storage, Version: buildVersion(), ProviderNames: names, NewProvider: newClient, Authenticate: newClient(initial).CheckSelectionAuth}
	opts.StartingMode = func() (string, error) {
		if modeOverride {
			return mode, nil
		}
		return profile.PermissionMode(storage)
	}
	opts.Open = func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
		client := newClient(initial)
		w, err := workspace.OpenConfigured(cwd, client.AuthPath, storage, cwd, profile.DirectoryLaunch{})
		if err != nil {
			return nil, err
		}
		w.ContextLimits.Apply(limits)
		var s *session.Session
		if id == "" {
			s, err = session.Open(storage, w.Root, false)
		} else {
			s, err = session.OpenStoredID(storage, w.Root, id)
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
			client.Model = s.SavedModel(connection)
			if err := client.CheckSelectionAuth(ctx); err != nil {
				s.Close()
				return nil, err
			}
		}
		if client.Model == "" {
			client.Model = client.SavedModel(s)
		}
		if client.Model == "" {
			client.Model, err = profile.Model(storage, client.ConnectionID())
		}
		if client.Model == "" && client.Protocol == "google" && client.Connection == nil {
			client.Model = provider.GoogleDefaultModel
		}
		if err == nil && client.Protocol == "gateway" && client.Model == "" {
			client.Model = provider.GatewayDefaultModel
		}
		if err == nil && id == "" {
			initialEffort := effort
			if initialEffort == "" {
				initialEffort = w.DefaultEffort
			}
			if client.Model != "" || client.Connection != nil {
				err = s.SetModelSpeed(client.SessionConnectionID(), client.Model, initialEffort, fast, nil, profile.FastBinding(client.ConnectionID(), client.Model))
			} else if initialEffort != "" {
				err = s.SetEffort(initialEffort)
			}
		}
		if err == nil && id != "" && (overridden || client.Connection != nil && s.SavedConnection() != client.SessionConnectionID()) {
			err = s.SetModel(client.SessionConnectionID(), client.Model)
		}
		if err == nil && id == "" {
			var baseline bool
			baseline, err = profile.UltrafastDefault(storage, w.Root)
			if err == nil {
				err = s.InitializeUltrafast(baseline)
			}
		}
		if err != nil {
			s.Close()
			return nil, err
		}
		client.Routing = w.Routing.With(client.Routing)
		client.ReasoningEffort = s.ReasoningEffort
		client.FastMode = func() bool { return s.FastMode(nil, false) }
		a := &agent.Agent{HookSurface: "acp", Profile: storage, Mode: mode, Session: s, Workspace: w, Provider: client}
		a.EditorUltrafastOverride.Store(ultra)
		client.UltrafastMode = a.EditorUltrafastMode
		a.ChildProvider = childProvider(a, newClient)
		return a, nil
	}
	return opts
}
