package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"gx/internal/profile"
	"gx/internal/subprocess"
)

const workflowFlags = "--provider --model --effort --fast --no-fast --ultrafast --no-ultrafast --provider-order --provider-strict --no-provider-strict --permission-mode --ask --auto --full-access --yolo"

func workflowOptions(cli *flag.FlagSet, name string, args []string) (string, bool, error) {
	opts := strings.Fields(workflowFlags)
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		fs.Bool("create", false, "publish the completed draft using gh")
		for _, opt := range opts {
			f := cli.Lookup(opt[2:])
			fs.Var(f.Value, f.Name, f.Usage)
		}
		fmt.Printf("gx %s [options] [--] [context]\n\nDraft a GitHub %s using the current workspace. Use --create to publish via gh.\n\nOptions:\n", name, workflowLabel(name))
		if err := writeFlagGuide(os.Stdout, fs, name); err != nil {
			return "", false, err
		}
		return "", false, flag.ErrHelp
	}
	create := false
	for len(args) > 0 {
		word := args[0]
		if word == "--" {
			args = args[1:]
			break
		}
		if word == "-" || !strings.HasPrefix(word, "-") {
			break
		}
		args = args[1:]
		key, value, assigned := strings.Cut(strings.TrimLeft(word, "-"), "=")
		if key != "create" && !slices.Contains(opts, "--"+key) {
			return "", false, unknownFlag(word, append(opts, "--create"))
		}
		f := cli.Lookup(key)
		boolean := key == "create"
		if f != nil {
			b, ok := f.Value.(interface{ IsBoolFlag() bool })
			boolean = ok && b.IsBoolFlag()
		}
		if boolean {
			if assigned {
				return "", false, &usageError{"--" + key + " doesn't take a value"}
			}
			value = "true"
		} else if !assigned {
			if len(args) == 0 {
				return "", false, &usageError{"--" + key + " needs a value"}
			}
			value, args = args[0], args[1:]
		}
		if key == "create" {
			create = true
			continue
		}
		if key == "permission-mode" && !profile.ValidMode(value) {
			return "", false, &usageError{"invalid permission mode " + value}
		}
		if err := cli.Set(key, value); err != nil {
			return "", false, &usageError{err.Error()}
		}
	}
	return strings.Join(args, " "), create, nil
}

func workflowLabel(name string) string {
	if name == "pr" {
		return "pull request"
	}
	return "issue"
}

// Snapshot commands are noninteractive and their output is bounded, including config listings.
type gitOutput struct{ buf bytes.Buffer }

func (w *gitOutput) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > 1<<20 {
		return 0, errors.New("git output exceeds 1 MiB")
	}
	return w.buf.Write(p)
}

func workflowPrompt(ctx context.Context, name, extra string) (string, error) {
	snapshot, err := workflowSnapshot(ctx, name == "pr")
	if err != nil {
		return "", err
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "Draft a GitHub %s. Use the language of the current session.\n", workflowLabel(name))
	if extra = strings.TrimSpace(extra); extra != "" {
		fmt.Fprintf(&prompt, "Additional context: %s\n", extra)
	}
	prompt.WriteString("Use this Git snapshot first. Inspect relevant files if more context is needed.\n\n")
	prompt.WriteString(snapshot)
	sections := "## Summary and ## Testing"
	if name == "issue" {
		sections = "## Summary, ## Steps to Reproduce, ## Expected, and ## Actual"
	}
	fmt.Fprintf(&prompt, "\nReturn a plain-text title line, a blank line, then a Markdown body with sections %s. Only draft the text. The CLI handles publication.", sections)
	return prompt.String(), nil
}

func workflowGitExecutable() string {
	candidates := []string{"/usr/bin/git", "/bin/git", "/usr/local/bin/git", "/opt/homebrew/bin/git", "/opt/local/bin/git", "/run/current-system/sw/bin/git"}
	if runtime.GOOS == "windows" {
		base := os.Getenv("ProgramFiles")
		candidates = []string{filepath.Join(base, "Git", "cmd", "git.exe"), filepath.Join(base, "Git", "bin", "git.exe")}
	}

	for _, path := range candidates {
		if info, err := os.Stat(path); filepath.IsAbs(path) && err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

func workflowSnapshot(ctx context.Context, requireRepo bool) (string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	prefix := []string{"--no-pager", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "log.showSignature=false", "-c", "protocol.allow=never"}
	git := workflowGitExecutable()
	run := func(args ...string) (string, bool) {
		cmd := exec.CommandContext(queryCtx, git, append(slices.Clone(prefix), args...)...)
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
		if root := os.Getenv("SystemRoot"); root != "" {
			cmd.Env = append(cmd.Env, "SystemRoot="+root)
		}
		var out gitOutput
		cmd.Stdout = &out
		subprocess.Configure(cmd)
		cmd.WaitDelay = time.Second
		err := cmd.Run()
		return strings.TrimSpace(out.buf.String()), err == nil
	}
	inside, ok := run("rev-parse", "--is-inside-work-tree")
	if requireRepo && git != "" && queryCtx.Err() == nil && (!ok || inside != "true") {
		return "", errors.New("pr: requires running inside a git repository")
	}
	var snapshot strings.Builder
	snapshot.WriteString("Git snapshot\n")
	config, ready := run("config", "--null", "--name-only", "--list")
	for _, key := range strings.Split(config, "\x00") {
		space, rest, _ := strings.Cut(key, ".")
		i := strings.LastIndexByte(rest, '.')
		if i < 0 {
			continue
		}
		group, field := rest[:i], rest[i+1:]
		if (space == "filter" || space == "hook") && (group == "" || strings.Contains(group, "=")) {
			ready = false
			break
		}
		switch {
		case space == "filter" && (field == "clean" || field == "smudge" || field == "process"):
			prefix = append(prefix, "-c", key+"=")
		case space == "hook" && field == "command":
			prefix = append(prefix, "-c", "hook."+group+".enabled=false")
		}
	}
	for _, part := range []struct {
		label, fallback string
		args            []string
	}{
		{"Branch", "unavailable", []string{"branch", "--show-current"}},
		{"Status", "unavailable", []string{"status", "--ignore-submodules=all", "--short", "--branch"}},
		{"Recent commits", "unavailable", []string{"log", "--no-ext-diff", "--no-textconv", "--oneline", "-5"}},
		{"Staged diff stat", "none", []string{"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--stat", "--cached"}},
		{"Unstaged diff stat", "none", []string{"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--stat"}},
	} {
		value := part.fallback
		if inside == "true" && ready {
			if out, ok := run(part.args...); ok && out != "" {
				value = out
			}
		}
		if part.label == "Branch" {
			fmt.Fprintf(&snapshot, "Branch: %s\n", value)
		} else {
			fmt.Fprintf(&snapshot, "\n%s:\n%s\n", part.label, value)
		}
	}
	return snapshot.String(), ctx.Err()
}

func publishWorkflow(ctx context.Context, name, final string) error {
	title, body, ok := strings.Cut(strings.TrimSpace(final), "\n")
	title = strings.TrimSpace(title)
	bare := strings.TrimLeft(title, "#")
	if n := len(title) - len(bare); n >= 1 && n <= 6 && (bare == "" || bare[0] == ' ' || bare[0] == '\t') {
		title = strings.TrimSpace(bare)
	}
	if len(title) > 4 && strings.HasPrefix(title, "**") && strings.HasSuffix(title, "**") && !strings.Contains(title[2:len(title)-2], "**") {
		title = strings.TrimSpace(title[2 : len(title)-2])
	}
	if !ok || title == "" || strings.TrimSpace(body) == "" {
		return fmt.Errorf("%s: failed to parse drafted %s title/body", name, map[string]string{"pr": "PR", "issue": "issue"}[name])
	}
	cmd := exec.CommandContext(ctx, "gh", name, "create", "--title", title, "--body-file", "-")
	subprocess.Configure(cmd)
	cmd.Stdin = strings.NewReader(strings.TrimSpace(body))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("%s: gh CLI not found in PATH", name)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = "gh command failed"
		}
		return fmt.Errorf("%s: %s", name, detail)
	}
	msg := strings.TrimSpace(string(output))
	if msg == "" {
		msg = "created successfully"
	}
	_, err = fmt.Fprintln(os.Stdout, msg)
	return err
}
