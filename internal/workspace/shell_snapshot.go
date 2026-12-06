package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// These startup capture scripts follow fx's shell_resolver.zig.
//
//go:embed snapshot_bash.sh
var bashCapture string

//go:embed snapshot_zsh.sh
var zshCapture string

type shellSnapshot struct {
	names                 map[string]struct{}
	path, replay, zdotdir string
	env                   []string
	files                 []startupFile
}

type startupFile struct {
	path               string
	inode, device      uint64
	size, mtime, ctime int64
}

func startupFiles(shell, moved string) []startupFile {
	system := []string{"/etc/profile", "/etc/bash.bashrc", "/etc/bashrc"}
	user := []string{".bash_profile", ".bash_login", ".profile", ".bashrc"}
	dirs := []string{os.Getenv("HOME")}
	if filepath.Base(shell) == "zsh" {
		system = []string{"/etc/zshenv", "/etc/zprofile", "/etc/zshrc", "/etc/zlogin", "/etc/zsh/zshenv", "/etc/zsh/zprofile", "/etc/zsh/zshrc", "/etc/zsh/zlogin"}
		user = []string{".zshenv", ".zprofile", ".zshrc", ".zlogin"}
		dirs = append(dirs, os.Getenv("ZDOTDIR"), moved)
	}
	for i, dir := range dirs {
		if dir != "" && !slices.Contains(dirs[:i], dir) {
			for _, name := range user {
				system = append(system, filepath.Join(dir, name))
			}
		}
	}
	files := make([]startupFile, 0, len(system))
	for _, path := range system {
		files = append(files, stampStartupFile(path))
	}
	return files
}

type shellSnapshotCache struct {
	mu      sync.Mutex
	epoch   uint64
	dirty   bool
	loading chan struct{}
	current *shellSnapshot // A nil environment records a failed capture.
}

var startupCache shellSnapshotCache

func (c *shellSnapshotCache) invalidateLocked() {
	if !c.dirty {
		c.epoch++
		c.dirty = true
	}
	c.current = nil
}

// ShellApprovalEpoch identifies the startup configuration used for in-memory grants.
func ShellApprovalEpoch() uint64 {
	startupCache.mu.Lock()
	defer startupCache.mu.Unlock()
	return startupCache.epoch
}

func ReloadShellStartup() uint64 {
	startupCache.mu.Lock()
	defer startupCache.mu.Unlock()
	startupCache.invalidateLocked()
	return startupCache.epoch
}

func (c *shellSnapshotCache) checkLocked() {
	if s := c.current; s != nil && !slices.Equal(s.files, startupFiles(s.path, s.zdotdir)) {
		c.invalidateLocked()
	}
}

func (c *shellSnapshotCache) revision(shell string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checkLocked()
	if shell != "" && c.current != nil && c.current.path != shell {
		c.invalidateLocked()
	}
	return c.epoch
}

// A failed capture leaves aliases unknown. A ready capture can identify
// redefinitions even when the word appears inside a compound command.
func (c *shellSnapshotCache) needsReview(shell, command string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.current
	if s == nil || s.path != shell {
		return false
	}
	if s.env == nil {
		return true
	}
	for _, word := range strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(" \t\r\n;|&()<>'\"`$\\{}!", r) }) {
		if _, ok := s.names[word]; ok {
			return true
		}
	}
	return false
}

func (c *shellSnapshotCache) acquire(ctx context.Context, shell, dir string, approved uint64) (*shellSnapshot, error) {
	for {
		c.mu.Lock()
		c.checkLocked()
		if c.epoch != approved {
			c.mu.Unlock()
			return nil, errors.New("shell startup changed after approval; request the command again")
		}
		if s := c.current; s != nil {
			if s.path == shell {
				c.mu.Unlock()
				return s, nil
			}
			c.invalidateLocked()
			c.mu.Unlock()
			continue
		}
		if wait := c.loading; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		wait := make(chan struct{})
		c.loading = wait
		c.dirty = false
		epoch := c.epoch
		c.mu.Unlock()
		s := captureStartup(ctx, shell, dir)
		c.mu.Lock()
		if epoch == c.epoch && ctx.Err() == nil {
			c.current = s
		}
		close(wait)
		c.loading = nil
		c.mu.Unlock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if epoch != c.revision("") {
			return nil, errors.New("shell startup changed during capture; request the command again")
		}
		return s, nil
	}
}

type captureBuffer struct{ data bytes.Buffer }

func (b *captureBuffer) Write(p []byte) (int, error) {
	if b.data.Len()+len(p) > 8<<20 {
		return 0, errors.New("shell startup capture exceeds 8 MiB")
	}
	return b.data.Write(p)
}

func captureStartup(ctx context.Context, shell, dir string) *shellSnapshot {
	s := &shellSnapshot{path: shell, files: startupFiles(shell, "")}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return s
	}
	id := hex.EncodeToString(nonce[:])
	script := bashCapture
	if filepath.Base(shell) == "zsh" {
		script = zshCapture
	}
	run := ShellRun{Profile: "user", ShellPath: shell, Command: strings.ReplaceAll(script, "@NONCE@", id)}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, run.profileArgs()...)
	cmd.Dir = dir
	cmd.Env = append(childEnvironment(), "AI_AGENT=gx")
	configureProcess(cmd)
	cmd.WaitDelay = time.Second
	var buf captureBuffer
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil {
		return s
	}
	tag := "GXSNAP:" + id + ":"
	_, payload, ok := strings.Cut(buf.data.String(), tag+"ENV\x00")
	if !ok {
		return s
	}
	env, rest, ok := strings.Cut(payload, tag+"NAMES\x00")
	if !ok {
		return s
	}
	names, rest, ok := strings.Cut(rest, tag+"REPLAY\x00")
	if !ok {
		return s
	}
	replay, _, ok := strings.Cut(rest, "\x00"+tag+"END\x00")
	if !ok {
		return s
	}
	var kept []string
	for _, entry := range strings.Split(strings.TrimSuffix(env, "\x00"), "\x00") {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			return s
		}
		switch name {
		case "PWD", "OLDPWD", "SHLVL", "_", "GX_MCP_LOOKUP_V1", "GX_API_KEY", "OPENAI_API_KEY", "BASH_ENV":
			continue
		case "ZDOTDIR":
			s.zdotdir = value
		}
		kept = append(kept, entry)
	}
	if s.zdotdir != "" {
		extended := startupFiles(shell, s.zdotdir)
		s.files = append(s.files, extended[len(s.files):]...)
	}
	s.names = make(map[string]struct{})
	for _, name := range strings.Split(names, "\x00") {
		if name != "" {
			s.names[name] = struct{}{}
		}
	}
	s.env, s.replay = kept, replay
	return s
}

// The replay travels on stdin so a large collection of functions fits without
// consuming argv space. The user's command sees EOF, as in a normal captured run.
// Keep a failed generation on full startup until its fingerprint changes.
func (c *shellSnapshotCache) replayFailed(s *shellSnapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == s {
		c.current = &shellSnapshot{path: s.path, files: s.files, zdotdir: s.zdotdir}
	}
}

func (s *shellSnapshot) command(ctx context.Context, command string, status *os.File) *exec.Cmd {
	args := []string{"--noprofile", "--norc", "-O", "expand_aliases"}
	// Older Bash releases can stop reading a pipe at the first buffer boundary.
	load := `if (( BASH_VERSINFO[0] < 4 )); then \builtin eval -- "$(< /dev/stdin)"; else \builtin source /dev/stdin; fi`
	if filepath.Base(s.path) == "zsh" {
		args = []string{"-f"}
		load = `\builtin source /dev/stdin`
		command = `(( ${+functions[builtin]} )) && \unfunction builtin; \builtin unsetopt equals; \builtin trap - TERM; ` + command
	}
	// FD 3 is private to the bootstrap. An explicit start byte makes a user
	// command returning 125 distinguishable from a pre-command restore failure.
	bootstrap := `unset __gx_snapshot_ready; { ` + load + `; } 9>&2 2>/dev/null; __gx_status=$?; if [[ -z ${__gx_snapshot_ready-} ]]; then \builtin printf F >&3; \builtin exit 125; fi; \builtin exit "$__gx_status"`
	args = append(args, "-c", bootstrap)
	cmd := exec.CommandContext(ctx, s.path, args...)
	quoted := "'" + strings.ReplaceAll(command, "'", `'\''`) + "'"
	cmd.ExtraFiles = []*os.File{status}
	cmd.Stdin = strings.NewReader(s.replay + "\n__gx_snapshot_ready=1\n" + `\builtin printf S >&3` + "\n" + `\builtin eval -- ` + quoted + " </dev/null 2>&9 9>&- 3>&-\n")
	cmd.Env = slices.Clone(s.env)
	return cmd
}
