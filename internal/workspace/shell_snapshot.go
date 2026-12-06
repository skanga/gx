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
	failure               string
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
	mu                     sync.Mutex
	epoch                  uint64
	dirty                  bool
	loading                chan struct{}
	current                *shellSnapshot // A nil environment records a failed capture.
	uiNotice, resultNotice string
}

var startupCache shellSnapshotCache

// The terminal and the tool result each report a fallback once.
func (c *shellSnapshotCache) setCurrentLocked(s *shellSnapshot) {
	c.current = s
	notice := ""
	if s.failure != "" {
		notice = "shell snapshot unavailable (" + s.failure + "); startup files run for every command"
	}
	c.uiNotice, c.resultNotice = notice, notice
}

// TakeShellStartupNotice returns the pending user-facing fallback notice once.
func TakeShellStartupNotice() string {
	startupCache.mu.Lock()
	defer startupCache.mu.Unlock()
	notice := startupCache.uiNotice
	startupCache.uiNotice = ""
	return notice
}

func (c *shellSnapshotCache) takeResultNotice() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	notice := c.resultNotice
	c.resultNotice = ""
	return notice
}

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
		wait := c.loading
		if wait == nil {
			wait = make(chan struct{})
			c.loading = wait
			c.dirty = false
			// Startup capture belongs to the cache. A cancelled command
			// can leave another caller waiting for the same generation.
			go c.capture(shell, dir, approved, wait)
		}
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (c *shellSnapshotCache) capture(shell, dir string, epoch uint64, done chan struct{}) {
	snapshot := captureStartup(context.Background(), shell, dir)
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch == c.epoch {
		c.setCurrentLocked(snapshot)
	}
	c.loading = nil
	close(done)
}

// Read only through the final marker. Login scripts can leave the shell or a
// descendant holding stdout open after the snapshot has been written.
func readStartupPayload(ctx context.Context, cmd *exec.Cmd, end []byte) ([]byte, string) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "the login shell could not start"
	}
	defer stdout.Close()
	configureCaptureSession(cmd)
	if err := cmd.Start(); err != nil {
		return nil, "the login shell could not start"
	}
	stop := context.AfterFunc(ctx, func() { stdout.Close() })
	defer func() { stop(); endCaptureSession(cmd); cmd.Wait() }()
	var payload bytes.Buffer
	var chunk [64 << 10]byte
	for {
		n, err := stdout.Read(chunk[:])
		if ctx.Err() != nil {
			return nil, "the login shell did not finish within 10 s"
		}
		if payload.Len()+n > 8<<20 {
			return nil, "the captured state exceeded 8 MiB"
		}
		start := max(0, payload.Len()-len(end)+1)
		payload.Write(chunk[:n])
		if i := bytes.Index(payload.Bytes()[start:], end); i >= 0 {
			return payload.Bytes()[:start+i+len(end)], ""
		}
		if err != nil {
			return nil, "the login shell exited before reporting its state"
		}
	}
}

func captureStartup(ctx context.Context, shell, dir string) *shellSnapshot {
	s := &shellSnapshot{path: shell, files: startupFiles(shell, ""), failure: "the login shell exited before reporting its state"}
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
	cmd := exec.Command(shell, run.profileArgs()...)
	cmd.Dir = dir
	cmd.Env = append(childEnvironment(), "AI_AGENT=gx")
	tag := "GXSNAP:" + id + ":"
	data, failure := readStartupPayload(ctx, cmd, []byte("\x00"+tag+"END\x00"))
	if failure != "" {
		s.failure = failure
		return s
	}
	if !s.parsePayload(string(data), tag) {
		return s
	}
	if s.zdotdir != "" {
		extended := startupFiles(shell, s.zdotdir)
		s.files = append(s.files, extended[len(s.files):]...)
	}
	return s
}

func (s *shellSnapshot) parsePayload(data, tag string) bool {
	_, rest, ok := strings.Cut(data, tag+"ENV\x00")
	if !ok {
		return false
	}
	env := make([]string, 0)
	names := make(map[string]struct{})
	inNames := false
	for {
		var entry string
		entry, rest, ok = strings.Cut(rest, "\x00")
		if !ok {
			return false
		}
		if inNames {
			if entry == tag+"REPLAY" {
				break
			}
			if entry != "" {
				names[entry] = struct{}{}
			}
			continue
		}
		if entry == tag+"NAMES" {
			inNames = true
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return false
		}
		switch key {
		case "PWD", "OLDPWD", "SHLVL", "_", "GX_MCP_LOOKUP_V1", "GX_API_KEY", "OPENAI_API_KEY", "BASH_ENV":
			continue
		case "ZDOTDIR":
			s.zdotdir = value
		}
		env = append(env, entry)
	}
	replay, _, ok := strings.Cut(rest, "\x00"+tag+"END\x00")
	if !ok {
		return false
	}
	s.env, s.names, s.replay, s.failure = env, names, replay, ""
	return true
}

// Keep a failed generation on full startup until its fingerprint changes.
func (c *shellSnapshotCache) replayFailed(s *shellSnapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == s {
		c.setCurrentLocked(&shellSnapshot{path: s.path, files: s.files, zdotdir: s.zdotdir, failure: "the captured state could not be restored"})
	}
}

// The replay travels on stdin so a large collection of functions fits without
// consuming argv space. The user command sees EOF.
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
