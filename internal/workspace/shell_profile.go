package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Login-shell selection uses the account record. SHELL can refer to a different
// shell from the one that provides the user's startup files.
func accountShell(ctx context.Context) (string, error) {
	account, err := user.Current()
	if err != nil {
		return "", err
	}
	var configured string
	if runtime.GOOS == "darwin" {
		out, err := exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+account.Username, "UserShell").Output()
		if err == nil {
			configured = strings.TrimSpace(strings.TrimPrefix(string(out), "UserShell:"))
		}
	} else {
		readRecord := func(records []byte) string {
			for _, line := range strings.Split(string(records), "\n") {
				fields := strings.Split(line, ":")
				if len(fields) == 7 && fields[2] == account.Uid {
					return fields[6]
				}
			}
			return ""
		}
		records, _ := os.ReadFile("/etc/passwd")
		configured = readRecord(records)
		if configured == "" {
			out, _ := exec.CommandContext(ctx, "/usr/bin/getent", "passwd", account.Uid).Output()
			configured = readRecord(out)
		}
	}
	if !filepath.IsAbs(configured) {
		return "", fmt.Errorf("could not resolve an absolute login shell for %s", account.Username)
	}
	return configured, nil
}

func loginShell(ctx context.Context) (string, error) {
	configured, err := accountShell(ctx)
	if err != nil {
		return "", err
	}
	if supportedProfileShell(configured) {
		return configured, nil
	}
	name := "bash"
	if runtime.GOOS == "darwin" {
		name = "zsh"
	}
	for _, dir := range []string{"/bin", "/usr/bin", "/run/current-system/sw/bin"} {
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("no executable %s fallback for login shell %s", name, configured)
}

func supportedProfileShell(path string) bool {
	return filepath.IsAbs(path) && (filepath.Base(path) == "bash" || filepath.Base(path) == "zsh")
}

func parseShellExecutable(raw json.RawMessage) (path string, clean bool, err error) {
	var fields map[string]json.RawMessage
	if len(raw) > 0 && raw[0] == '"' {
		var nested string
		if err := json.Unmarshal(raw, &nested); err != nil {
			return "", false, err
		}
		raw = json.RawMessage(nested)
	}
	var kind string
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["kind"], &kind) != nil || kind != "executable" ||
		json.Unmarshal(fields["path"], &path) != nil || !supportedProfileShell(path) || strings.ContainsRune(path, 0) {
		return "", false, shellProblem("shell requires kind=executable and an absolute Bash or Zsh path.", nil)
	}
	for key, value := range fields {
		switch key {
		case "kind", "path":
		case "clean_start":
			if string(value) != "true" && string(value) != "false" {
				return "", false, shellProblem("shell.clean_start must be a boolean.", nil)
			}
			clean = string(value) == "true"
		default:
			return "", false, shellProblem("Unknown shell executable field.", nil)
		}
	}
	return path, clean, nil
}

// A redundant login shell on a captured command can be elided only if doing
// so preserves the requested startup mode.
func (r *ShellRun) selectExecutable(raw json.RawMessage) error {
	path, clean, err := parseShellExecutable(raw)
	if err != nil {
		return err
	}
	if !r.TTY {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		login, err := accountShell(ctx)
		if err != nil || path != login || clean && r.Profile != "clean" {
			return shellProblem("shell applies only with tty=true.", nil)
		}
	} else if r.Profile != "" {
		return shellProblem("Choose either profile or shell.", nil)
	}
	r.ShellPath = path
	if r.Profile == "" {
		r.Profile = "user"
		if clean {
			r.Profile = "clean"
		}
	}
	return nil
}

func (r ShellRun) profileArgs() []string {
	var args []string
	command := r.Command
	if filepath.Base(r.ShellPath) == "bash" {
		if r.Profile == "clean" {
			args = []string{"--noprofile", "--norc"}
		} else {
			args = []string{"--login"}
			if !r.TTY {
				args = append(args, "-O", "expand_aliases")
			}
		}
		if r.TTY {
			args = append(args, "-i")
		}
	} else {
		if r.Profile == "clean" {
			args = []string{"-f"}
		} else {
			args = []string{"-l"}
		}
		if r.TTY || r.Profile == "user" {
			args = append(args, "-i")
		}
		if !r.TTY {
			prelude := `(( ${+functions[builtin]} )) && \unfunction builtin; \builtin unsetopt equals; `
			if r.Profile == "user" {
				prelude += `\builtin trap - TERM; `
			}
			command = prelude + command
		}
	}
	return append(args, "-c", command)
}
