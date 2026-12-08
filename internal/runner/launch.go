package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/safepath"
)

// Launch holds a captured provider invocation. The user's command is the last
// argument, including any shell metacharacters, for the provider to interpret.
type Launch struct {
	Argv             []string
	Placement        string
	PermissionPrefix string
}

func (c Config) Launch(ctx context.Context, setup *Setup, storage, root, cwd, target, command string) (*Launch, error) {
	if len(c.Provider) == 0 {
		login, err := loadVercelLogin(time.Now())
		if err != nil {
			return nil, err
		}
		if err := setup.discover(ctx, storage, login, c.Remote); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("the command requires the %s runner, which is unavailable", target)
	}
	program, err := exec.LookPath(c.Provider[0])
	if err != nil {
		return nil, fmt.Errorf("sandbox provider: %w", err)
	}
	storage, err = filepath.EvalSymlinks(storage)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Join(storage, "sandbox"))
	if err != nil {
		return nil, err
	}
	parent, err := safepath.Open(dir, true)
	if err != nil {
		return nil, err
	}
	parent.Close()
	state := filepath.Join(dir, "state")
	if err := os.Mkdir(state, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	f, err := safepath.Open(state, true)
	if err != nil {
		return nil, err
	}
	f.Close()
	mode, profile, _ := strings.Cut(target, ":")
	args := append([]string{program}, c.Provider[1:]...)
	args = append(args, c.ProviderArgs...)
	args = append(args, "run", "--mode", mode, "--root", root, "--cwd", cwd, "--state", state)
	prefix := "@fx-placement:remote:provider:"
	switch mode {
	case "remote":
		for _, name := range c.Env {
			args = append(args, "--env", name)
		}
	case "isolated":
		if profile == "" {
			profile = "default"
		}
		prefix = "@fx-placement:isolated/" + profile + ":provider:"
		args = append(args, "--profile", profile)
		args = append(args, c.Profiles[profile]...)
	default:
		return nil, fmt.Errorf("invalid sandbox placement %q", target)
	}
	return &Launch{Argv: append(args, "--", command), Placement: target, PermissionPrefix: prefix}, nil
}
