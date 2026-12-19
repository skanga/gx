// Package sdk embeds the gx coding agent in a Go process.
package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sync"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

// ErrBusy indicates that a prompt is already running on this engine.
var ErrBusy = errors.New("gx session already has an active turn")

// ModelOptionError reports an unavailable model capability during Open.
type ModelOptionError = provider.ModelOptionError

// Options configures one local workspace session. StateDir is the gx profile
// directory containing saved sessions and, for Codex, codex-auth.json.
type Options struct {
	Workspace, StateDir    string
	SessionID              string          // Empty starts a new session.
	InMemory               bool            // Keep session history in memory. Export Checkpoint to reopen it.
	Provider               string          // chat (default), gateway, codex, host-authorized google or grok, or a custom provider name.
	CustomProvider         json.RawMessage // Settings-style definition for a custom chat provider.
	Model, BaseURL, APIKey string
	Effort                 string
	Fast, Ultrafast        *bool
	// Checkpoint restores a fresh session from FXCP bytes. ReadCheckpointImage
	// supplies original bytes for images a checkpoint identifies by SHA-256.
	Checkpoint           []byte
	ReadCheckpointImage  func(sha256 string) ([]byte, error)
	HTTPClient           *http.Client
	HostAuthorizedCustom bool // Transport authenticates custom requests and masks secrets in error responses.
	SystemPrompt         string
	// HostInstructions supplies the complete system message, including an explicitly empty one.
	HostInstructions *string
	PermissionMode   string // ask (default), auto, or full-access.
	// Confirm runs synchronously when the agent needs permission. Its context
	// is cancelled with the turn. Returning false declines this tool call.
	Confirm func(context.Context, string) (bool, error)
}

// Engine owns a saved session and its active shell jobs. Use Open to create one.
type Engine struct {
	a         *agent.Agent
	hooks     agent.SessionHooks
	mu        sync.Mutex
	cancel    context.CancelFunc
	active    sync.WaitGroup
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

func Open(opts Options) (*Engine, error) {
	if opts.Checkpoint != nil && opts.SessionID != "" {
		return nil, errors.New("checkpoint requires a fresh session")
	}
	a, err := openAgent(context.Background(), opts)
	if err != nil {
		return nil, err
	}
	e := &Engine{a: a}
	if opts.Checkpoint != nil {
		if err := a.Session.RestoreEngineCheckpointWithImages(opts.Checkpoint, opts.ReadCheckpointImage); err != nil {
			_ = e.Close()
			return nil, err
		}
	}
	return e, nil
}

// Google and Grok in the SDK use a host-authorized transport, independent
// of CLI sign-ins. Reject a missing transport before consulting local state.
func (opts Options) hostProvider() (bool, error) {
	if opts.CustomProvider == nil && opts.Provider == "gateway" {
		if opts.APIKey == "" || opts.BaseURL != "" {
			return false, errors.New("gateway requires apiKey and uses a fixed endpoint")
		}
		return true, nil
	}
	if opts.CustomProvider != nil && !opts.HostAuthorizedCustom {
		return false, nil
	}
	if opts.CustomProvider == nil && opts.Provider != "google" && opts.Provider != "grok" {
		return false, nil
	}
	if opts.HTTPClient == nil || opts.HTTPClient.Transport == nil || opts.BaseURL != "" || opts.APIKey != "" {
		return false, errors.New("provider requires a host-authorized HTTP transport")
	}
	return true, nil
}

func openAgent(ctx context.Context, opts Options) (*agent.Agent, error) {
	if opts.Workspace == "" || opts.StateDir == "" {
		return nil, errors.New("workspace and state directory are required")
	}
	if opts.CustomProvider == nil && opts.Provider == "gateway" && opts.Model == "" && opts.SessionID == "" {
		opts.Model = provider.GatewayDefaultModel
	}
	if opts.Model == "" && opts.SessionID == "" {
		return nil, errors.New("model is required for a new session")
	}
	if opts.Effort != "" {
		effort, err := model.ParseEffort(opts.Effort)
		if err != nil {
			return nil, err
		}
		opts.Effort = effort
	}
	host, err := opts.hostProvider()
	if err != nil {
		return nil, err
	}
	var connection *profile.ModProvider
	if opts.CustomProvider != nil {
		var err error
		connection, err = profile.ParseSDKProvider(opts.CustomProvider)
		if err != nil {
			return nil, err
		}
		if opts.Provider != "" && opts.Provider != connection.Name {
			return nil, errors.New("custom SDK provider name mismatch")
		}
		opts.Provider = connection.Name
	} else {
		switch opts.Provider {
		case "":
			opts.Provider = "chat"
		case "chat", "codex", "google", "grok", "gateway":
		default:
			return nil, errors.New("unsupported gx SDK provider: " + opts.Provider)
		}
	}
	if opts.PermissionMode == "" {
		opts.PermissionMode = "ask"
	}
	if !profile.ValidMode(opts.PermissionMode) {
		return nil, errors.New("invalid permission mode: " + opts.PermissionMode)
	}
	state, err := filepath.Abs(opts.StateDir)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(opts.Workspace)
	if err != nil {
		return nil, err
	}
	client := &provider.Client{HostCredentials: host, Connection: connection, Protocol: opts.Provider, Model: opts.Model, BaseURL: opts.BaseURL, APIKey: opts.APIKey, HTTP: opts.HTTPClient, AuthPath: filepath.Join(state, "codex-auth.json")}
	// Gateway SDK hosts choose the model. Keep explicit vision routing
	// on custom connections, but never add the CLI's Gateway helper.
	client.NativeImagesOnly = opts.Provider == "gateway" && connection == nil
	w, err := workspace.OpenConfigured(root, client.AuthPath, state, root, profile.DirectoryLaunch{})
	if err != nil {
		return nil, err
	}
	validateOptions := func() error {
		return client.ValidateSDKOptions(ctx, opts.Effort, opts.Fast != nil && *opts.Fast, opts.Ultrafast != nil && *opts.Ultrafast)
	}
	if client.Model != "" {
		if err := validateOptions(); err != nil {
			return nil, err
		}
	}
	var s *session.Session
	if opts.InMemory {
		if opts.SessionID != "" {
			return nil, errors.New("an in-memory session reopens from a checkpoint")
		}
		s, err = session.NewMemorySession(w.Root)
	} else if opts.SessionID == "" {
		s, err = session.Open(state, w.Root, false)
	} else {
		s, err = session.OpenWorkspaceID(state, w.Root, opts.SessionID)
	}
	if err != nil {
		return nil, err
	}
	if client.Model == "" {
		client.Model = client.SavedModel(s)
		if client.Model != "" {
			if err := validateOptions(); err != nil {
				_ = s.Close()
				return nil, err
			}
		}
	}
	if client.Model == "" {
		_ = s.Close()
		return nil, errors.New("model is required for this provider")
	}
	if err := s.SetModel(client.SessionConnectionID(), client.Model); err != nil {
		_ = s.Close()
		return nil, err
	}
	client.ReasoningEffort = s.ReasoningEffort
	if opts.Effort != "" {
		client.ReasoningEffort = func() string { return opts.Effort }
	}
	client.FastMode = func() bool { return s.FastMode(opts.Fast, false) }
	client.UltrafastMode = func() bool { return s.UltrafastMode(opts.Ultrafast) }
	a := &agent.Agent{Session: s, Workspace: w, Provider: client, Profile: state, Mode: opts.PermissionMode, SystemPrompt: opts.SystemPrompt, HostInstructions: opts.HostInstructions, Print: func(string) {}, EmbeddedClient: true, SessionTitles: new(bool), HookSurface: "sdk"}
	a.Confirm = func(ctx context.Context, request agent.ApprovalPrompt) (string, error) {
		if opts.Confirm == nil {
			return "", agent.ErrApprovalUnavailable
		}
		yes, err := opts.Confirm(ctx, request.Text)
		if err != nil {
			return "", err
		}
		if yes {
			return "yes", nil
		}
		return "no", nil
	}
	return a, nil
}

// ID identifies the session for a later Open with the same workspace and profile.
func (e *Engine) ID() string { return e.a.Session.ID() }

// CheckpointMeta identifies the runtime, tool set, and model that saved a checkpoint.
type CheckpointMeta = session.CheckpointMeta

// RestoredCheckpointMeta returns the metadata from the imported checkpoint.
func (e *Engine) RestoredCheckpointMeta() CheckpointMeta { return e.a.Session.RestoredCheckpointMeta() }

// Checkpoint exports completed and interrupted turns from an idle engine.
func (e *Engine) Checkpoint() ([]byte, error) { return e.CheckpointWithMeta(CheckpointMeta{}) }

// CheckpointWithMeta attaches host-supplied metadata to the exported history.
func (e *Engine) CheckpointWithMeta(meta CheckpointMeta) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errors.New("gx engine is closed")
	}
	if e.cancel != nil {
		return nil, ErrBusy
	}
	return e.a.Session.EngineCheckpointWithMeta(meta)
}

// Prompt runs a turn, including tool calls, and returns its assistant text.
// Cancel ctx to interrupt the turn. Concurrent turns return ErrBusy.
func (e *Engine) Prompt(ctx context.Context, prompt string) (string, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return "", errors.New("gx engine is closed")
	}
	if e.cancel != nil {
		e.mu.Unlock()
		return "", ErrBusy
	}
	ctx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	e.active.Add(1)
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		e.cancel = nil
		e.active.Done()
		e.mu.Unlock()
	}()
	var output bytes.Buffer
	e.a.AssistantText = func(text string) { output.WriteString(text) }
	e.a.RestartAnswer = func(n int) { output.Truncate(output.Len() - n) }
	defer func() { e.a.AssistantText = nil; e.a.RestartAnswer = nil }()
	err := e.a.Run(ctx, prompt)
	return output.String(), err
}

// Close cancels and joins an active turn, stops shell jobs, and releases the
// session lock. Call it outside callbacks invoked by Prompt.
func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		if e.cancel != nil {
			e.cancel()
		}
		e.mu.Unlock()
		e.active.Wait()
		e.hooks.End(e.a, "exit")
		e.hooks.Close()
		e.a.Workspace.TerminateShellJobs()
		e.closeErr = e.a.Session.Close()
	})
	return e.closeErr
}
