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

const acpHelp = "gx acp [--provider name] [--model id] [--permission-mode mode] [--effort level]\nStart an Agent Client Protocol server over stdio."

func runACP(storage, mode, effort string, fast, ultra *bool, newClient func() *provider.Client) error {
	opts := acp.Options{Storage: storage, Version: buildVersion(), Authenticate: newClient().CheckSelectionAuth}
	opts.Open = func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
		client := newClient()
		w, err := workspace.OpenConfigured(cwd, client.AuthPath, storage, cwd, profile.DirectoryLaunch{})
		if err != nil {
			return nil, err
		}
		var s *session.Session
		if id == "" {
			s, err = session.Open(storage, w.Root, false)
		} else {
			s, err = session.OpenWorkspaceID(storage, w.Root, id)
		}
		if err != nil {
			return nil, err
		}
		if client.Model == "" {
			client.Model = s.SavedModel(client.ConnectionID())
		}
		if client.Model == "" {
			client.Model, err = profile.Model(storage, client.ConnectionID())
		}
		if err == nil && client.Protocol == "gateway" && client.Model == "" {
			client.Model = provider.GatewayDefaultModel
		}
		if err == nil && client.Model != "" {
			err = s.SetModelSpeed(client.ConnectionID(), client.Model, effort, fast, ultra, "")
		}
		if err == nil && effort != "" {
			err = s.SetEffort(effort)
		}
		if err != nil {
			s.Close()
			return nil, err
		}
		client.ReasoningEffort = s.ReasoningEffort
		client.FastMode = func() bool { return s.FastMode(fast, false) }
		client.UltrafastMode = func() bool { return s.UltrafastMode(ultra) }
		return &agent.Agent{Profile: storage, Mode: mode, Session: s, Workspace: w, Provider: client}, nil
	}
	return acp.Serve(context.Background(), os.Stdin, os.Stdout, opts)
}
