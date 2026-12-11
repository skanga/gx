package runner

import (
	"context"
	"crypto/sha256"

	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

func (c Config) Launch(ctx context.Context, setup *Setup, storage, root, cwd, target, command string, timeout time.Duration) (*Launch, error) {
	var args []string
	var destination *Destination
	var pin string
	if len(c.Provider) == 0 {
		login, err := loadVercelLogin(time.Now())
		if err != nil {
			return nil, err
		}
		destination, err = setup.discover(ctx, storage, root, login, c)
		if err != nil {
			return nil, err
		}
		program, err := os.Executable()
		if err != nil {
			return nil, err
		}
		args = []string{program, BuiltinSubcommand, "run", "--contract", "1"}
		pin = fmt.Sprintf("%x", sha256.Sum256([]byte(login.token)))
	} else {
		program, err := exec.LookPath(c.Provider[0])
		if err != nil {
			return nil, fmt.Errorf("sandbox provider: %w", err)
		}
		args = append([]string{program}, c.Provider[1:]...)
		args = append(args, c.ProviderArgs...)
		args = append(args, "run")
	}
	storage, err := filepath.EvalSymlinks(storage)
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
	defer parent.Close()
	stateDir, err := consentDir(parent, "state")
	if err != nil {
		return nil, err
	}
	defer stateDir.Close()
	state := stateDir.Name()
	mode, profile, _ := strings.Cut(target, ":")
	identity := "provider"
	if destination != nil {
		key, err := consentKey(root, destination.UserID)
		if err != nil {
			return nil, err
		}
		keyDir, err := consentDir(stateDir, key)
		if err != nil {
			return nil, err
		}
		state = keyDir.Name()
		keyDir.Close()
		identity = permissionProject(destination.ProjectID)
	}
	args = append(args, "--mode", mode, "--root", root, "--cwd", cwd, "--state", state)
	if destination != nil {
		grace := c.GraceMS
		if grace == 0 {
			grace = 5000
		}
		args = append(args, "--team", destination.TeamID, "--project", destination.ProjectID, "--token-sha256", pin, "--team-slug", destination.TeamSlug, "--project-name", destination.ProjectName, "--user-id", destination.UserID, "--grace-ms", strconv.Itoa(grace))
		if timeout > 0 {
			args = append(args, "--timeout-ms", strconv.FormatInt(timeout.Milliseconds(), 10))
		}
		for _, path := range c.Include[coveringFolder(c.Include, root)] {
			args = append(args, "--include", path)
		}
		for _, path := range c.BringBack[coveringFolder(c.BringBack, root)] {
			args = append(args, "--bring-back", path)
		}
		if c.VCPUs > 0 {
			args = append(args, "--vcpus", strconv.Itoa(c.VCPUs))
		}
	}
	prefix := "@fx-placement:remote:" + identity + ":"
	switch mode {
	case "remote":
		for _, name := range c.Env {
			args = append(args, "--env", name)
		}
	case "isolated":
		if profile == "" {
			profile = "default"
		}
		prefix = "@fx-placement:isolated/" + profile + ":" + identity + ":"
		args = append(args, "--profile", profile)
		args = append(args, c.Profiles[profile]...)
	default:
		return nil, fmt.Errorf("invalid sandbox placement %q", target)
	}
	return &Launch{Argv: append(args, "--", command), Placement: target, PermissionPrefix: prefix}, nil
}

func permissionProject(id string) string {
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02x", c)
		}
	}
	return b.String()
}
