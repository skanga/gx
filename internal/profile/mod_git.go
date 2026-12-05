package profile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/subprocess"
)

// A path may contain '@'. Only the last component of a Git URL carries a ref.
func parseModSource(arg string) (ModSource, bool, error) {
	var src ModSource
	switch {
	case arg == "":
		return src, false, errors.New("source path or URL cannot be empty")
	case len(arg) > 1024:
		return src, false, errors.New("source path or URL is too long")
	case strings.IndexFunc(arg, func(r rune) bool { return r < 32 || r == 127 }) >= 0:
		return src, false, errors.New("source path or URL has invalid characters")
	}
	start := -1
	switch {
	case strings.HasPrefix(arg, "git@") && strings.Contains(arg, ":"):
		start = strings.IndexByte(arg, ':')
	case strings.HasPrefix(arg, "https://"), strings.HasPrefix(arg, "ssh://"), strings.HasPrefix(arg, "file://"):
		hostStart := strings.Index(arg, "://") + 3
		if slash := strings.IndexByte(arg[hostStart:], '/'); slash >= 0 {
			start = hostStart + slash
		}
	default:
		return src, false, nil
	}
	if strings.Contains(arg, " ") {
		return src, true, errors.New("source URL contains a space")
	}
	if start >= 0 {
		start = max(start, strings.LastIndexByte(arg, '/'))
		if at := strings.IndexByte(arg[start:], '@'); at >= 0 {
			ref := arg[start+at+1:]
			if !sourceRef.MatchString(ref) || strings.Contains(ref, "..") {
				return src, true, errors.New("git ref is invalid")
			}
			arg = arg[:start+at]
			src.Ref = &ref
			src.Pinned = true
		}
	}
	src.Source = &arg
	return src, true, nil
}

func fetchMod(ctx context.Context, dir string, src *ModSource) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	clone := []string{"clone", "--quiet", "--depth", "1"}
	commitRef := src.Ref != nil && sourceCommit.MatchString(*src.Ref)
	if src.Ref != nil && !commitRef {
		clone = append(clone, "--branch", *src.Ref)
	}
	clone = append(clone, "--", *src.Source, dir)
	if _, err := runModGit(ctx, "", clone...); err != nil {
		return err
	}
	if commitRef {
		if _, err := runModGit(ctx, dir, "fetch", "--quiet", "--depth", "1", "origin", *src.Ref); err != nil {
			return err
		}
		if _, err := runModGit(ctx, dir, "checkout", "--quiet", "--detach", *src.Ref); err != nil {
			return err
		}
	}
	head, err := runModGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(head)
	if !sourceCommit.MatchString(head) || commitRef && head != *src.Ref {
		return errors.New("git returned an invalid commit hash")
	}
	src.Commit = &head
	return nil
}

var errGitOutput = errors.New("git output exceeded the limit")

type gitOutput struct {
	data   bytes.Buffer
	limit  int
	cancel context.CancelCauseFunc
}

func (o *gitOutput) Write(p []byte) (int, error) {
	if len(p) > o.limit-o.data.Len() {
		o.cancel(errGitOutput)
		return 0, errGitOutput
	}
	return o.data.Write(p)
}
func runModGit(parent context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + filepath.ToSlash(os.DevNull)}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	subprocess.Configure(cmd)
	cmd.WaitDelay = time.Second
	stdout := gitOutput{limit: 64 << 10, cancel: cancel}
	stderr := gitOutput{limit: 8 << 10, cancel: cancel}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if cause := context.Cause(ctx); cause != nil {
		return "", cause
	}
	if err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.data.String()), "\n")
		if line != "" {
			return "", fmt.Errorf("git failed: %s", line)
		}
		return "", fmt.Errorf("git failed: %w", err)
	}
	return stdout.data.String(), nil
}
