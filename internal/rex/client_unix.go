//go:build linux || darwin

package rex

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type client struct{ executable, block, config string }

func rexTarget() (bin, block string, ok bool) {
	bin, block = os.Getenv("REX_BIN_DIR"), os.Getenv("REX_BLOCK")
	ok = filepath.IsAbs(bin) && len(block) > 0 && len(block) <= 128 && strings.Trim(block, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789:_.-") == "" && strings.HasPrefix(os.Getenv("REX_SERVER"), "unix://")
	return
}

func environment(workspace string) (client, bool) {
	bin, block, ok := rexTarget()
	if !ok || os.Getuid() == 0 {
		return client{}, false
	}
	config := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(config) {
		home := os.Getenv("HOME")
		if !filepath.IsAbs(home) {
			return client{}, false
		}
		config = filepath.Join(home, ".config")
	}
	path := rexExecutable(bin, workspace)
	return client{path, block, filepath.Join(config, "rex")}, path != ""
}

func rexExecutable(bin, workspace string) string {
	path := filepath.Join(bin, "rex")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0022 != 0 {
		return ""
	}
	uid := int(info.Sys().(*syscall.Stat_t).Uid)
	if uid != 0 && uid != os.Getuid() {
		return ""
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(workspace, path)
	if err != nil || (rel != ".." && !strings.HasPrefix(rel, "../")) {
		return ""
	}
	return path
}

const maxAnswer = 64 << 10

// Keep the leader unreaped until its whole process group has been stopped.
// That reserves the pid while either the watchdog or this goroutine signals it.
func (c client) run(ctx context.Context, args ...string) ([]byte, bool) {
	return c.capture(ctx, maxAnswer, args...)
}

func (c client) capture(ctx context.Context, limit int, args ...string) ([]byte, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return nil, false
	}
	cmd := exec.Command(c.executable, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false
	}
	if err = cmd.Start(); err != nil {
		return nil, false
	}
	pid := cmd.Process.Pid
	kill := func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { kill(); close(stopped) })
	data, err := io.ReadAll(io.LimitReader(out, int64(limit)+1))
	ok := err == nil && len(data) <= limit
	if ok {
		ok = waitExited(pid) == nil
	}
	kill()
	if !stop() {
		<-stopped
	}
	err = cmd.Wait()
	return data, ok && err == nil && ctx.Err() == nil
}

type record int

const (
	missing record = iota
	trusted
	noRule
	other
)

func ownRecord(raw []byte, pid int) record {
	var answer map[string]json.RawMessage
	var records []map[string]json.RawMessage
	if len(raw) > maxAnswer || json.Unmarshal(raw, &answer) != nil || json.Unmarshal(answer["records"], &records) != nil || records == nil {
		return other
	}
	state := missing
	for _, r := range records {
		var owner map[string]json.RawMessage
		var recordPID *int
		if json.Unmarshal(r["owner"], &owner) != nil || json.Unmarshal(owner["pid"], &recordPID) != nil || recordPID == nil {
			return other
		}
		if *recordPID != pid || state != missing {
			continue
		}
		state = other
		if string(r["trusted"]) == "true" {
			state = trusted
			continue
		}
		var reason string
		if json.Unmarshal(r["untrusted_reason"], &reason) == nil && reason == "no_rule" {
			state = noRule
		}
	}
	return state
}

func (c client) wait(ctx context.Context, verify bool) record {
	var state record
	for attempt := 0; attempt < 10; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return missing
			case <-time.After(200 * time.Millisecond):
			}
		}
		data, ok := c.run(ctx, "block", "call", "-b", c.block, "program_resume_records")
		state = missing
		if ok {
			state = ownRecord(data, os.Getpid())
		}
		if state == trusted || !verify && state != missing {
			break
		}
	}
	return state
}
