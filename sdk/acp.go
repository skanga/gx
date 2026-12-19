package sdk

import (
	"context"
	"errors"
	"io"
	"path/filepath"

	"gx/internal/acp"
	"gx/internal/agent"
	"gx/internal/provider"
)

// ServeACP runs the editor protocol over a host-owned stream. Closing the input
// ends the runtime and releases its sessions. The host chooses the workspace
// and profile. Session creation and reopening are controlled by ACP requests.
func ServeACP(ctx context.Context, in io.Reader, out io.Writer, opts Options) error {
	if opts.Workspace == "" || opts.StateDir == "" {
		return errors.New("workspace and state directory are required")
	}
	root, err := filepath.Abs(opts.Workspace)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	opts.Workspace = root
	return acp.Serve(ctx, in, out, acp.Options{
		Storage:        opts.StateDir,
		HostWorkspace:  root,
		MemorySessions: opts.InMemory,
		NewKernel: func(ctx context.Context) (*agent.Agent, error) {
			kernel := opts
			kernel.InMemory = true
			kernel.SessionID = ""
			return openAgent(ctx, kernel)
		},
		ReadCheckpointImage: opts.ReadCheckpointImage,
		Authenticate: func(ctx context.Context) error {
			if host, err := opts.hostProvider(); host || err != nil {
				return err
			}
			protocol := opts.Provider
			if protocol == "" {
				protocol = "chat"
			}
			client := &provider.Client{Protocol: protocol, APIKey: opts.APIKey, AuthPath: filepath.Join(opts.StateDir, "codex-auth.json")}
			return client.CheckSelectionAuth(ctx)
		},
		Open: func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
			if filepath.Clean(cwd) != root {
				return nil, errors.New("session workspace differs from the host workspace")
			}
			sessionOptions := opts
			sessionOptions.SessionID = id
			return openAgent(ctx, sessionOptions)
		},
	})
}
