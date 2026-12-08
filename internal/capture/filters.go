package capture

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"gx/internal/subprocess"
)

// Git filters can start subprocesses. Resolve their executables outside the
// checkout and pass only the environment needed for Git and its helpers.
func filterGit(ctx context.Context, dir string, args ...string) *exec.Cmd {
	dirs := strings.Split("/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin:/opt/local/bin:/run/current-system/sw/bin", ":")
	name := "git"
	env := []string{"LC_ALL=C", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="}
	keys := []string{"HOME", "XDG_CONFIG_HOME"}
	if runtime.GOOS == "windows" {
		name = "git.exe"
		dirs = nil
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
			if filepath.IsAbs(root) {
				dirs = append(dirs, filepath.Join(root, "Git", "cmd"), filepath.Join(root, "Git", "mingw64", "bin"), filepath.Join(root, "Git", "usr", "bin"))
			}
		}
		if root := os.Getenv("SystemRoot"); filepath.IsAbs(root) {
			dirs = append(dirs, filepath.Join(root, "System32"))
		}
		keys = append(keys, "SystemRoot", "USERPROFILE", "LOCALAPPDATA", "TEMP", "TMP")
	}
	for _, key := range keys {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	var exe string
	for _, d := range dirs {
		if p, err := exec.LookPath(filepath.Join(d, name)); err == nil {
			exe = p
			break
		}
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(env, "PATH="+strings.Join(dirs, string(os.PathListSeparator)))
	cmd.Dir = dir
	subprocess.Configure(cmd)
	return cmd
}

// Ask Git to resolve includes in the capture store's context. Only filter
// settings from the system and global scopes enter the private staging repo.
func trustedFilters(ctx context.Context, store string) ([]string, error) {
	raw, err := scopedConfig(ctx, store, `^filter\..*\.(clean|process|required)$`)
	if err != nil {
		return nil, err
	}
	var env []string
	count := 0
	fields := bytes.Split(raw, []byte{0})
	for i := 0; i+1 < len(fields); i += 2 {
		scope := string(fields[i])
		if scope != "global" && scope != "system" {
			continue
		}
		key, value, ok := strings.Cut(string(fields[i+1]), "\n")
		if !ok {
			value = "true"
		}
		n := strconv.Itoa(count)
		env = append(env, "GIT_CONFIG_KEY_"+n+"="+key, "GIT_CONFIG_VALUE_"+n+"="+value)
		count++
	}
	if count > 0 {
		// Git LFS must retain the original content beyond scratch cleanup.
		n := strconv.Itoa(count)
		env = append(env, "GIT_CONFIG_KEY_"+n+"=lfs.storage", "GIT_CONFIG_VALUE_"+n+"="+filepath.Join(store, "lfs"), "GIT_CONFIG_COUNT="+strconv.Itoa(count+1))
	}
	return env, nil
}

// Read config as data. --show-scope preserves the origin of included files,
// including when a repository defines a driver with the same name as a global one.
func scopedConfig(ctx context.Context, dir, pattern string) ([]byte, error) {
	return gitConfigOutput(ctx, dir, "--null", "--show-scope", "--get-regexp", pattern)
}

func gitConfigOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := filterGit(ctx, dir, append([]string{"config", "--includes"}, args...)...)
	for _, key := range []string{"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	var output gitOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, nil
		}
		return nil, err
	}
	return output.data.Bytes(), nil
}
