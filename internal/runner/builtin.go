package runner

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gx/internal/gateway"
	"gx/internal/safepath"
)

const BuiltinSubcommand = "__gx_runner__"

var requiredFlags = []string{"--contract", "--mode", "--root", "--cwd", "--state", "--team", "--project", "--token-sha256", "--team-slug", "--project-name", "--user-id", "--grace-ms"}
var optionalFlags = []string{"--timeout-ms", "--vcpus", "--include", "--bring-back", "--env", "--profile"}

type builtinRun struct {
	flags                                map[string]string
	env, include, bringBack, profileArgs []string
	command                              string
}

// Check the host's contract before reporting any other malformed argument.
// Even an older host's unrecognized arguments must produce the update notice.
func supportedContract(args []string) bool {
	for i := 0; i < len(args); i++ {
		word := args[i]
		switch {
		case word == "--":
			return false
		case word == "--contract":
			return i+1 < len(args) && args[i+1] == "1"
		case strings.HasPrefix(word, "--contract="):
			return false
		case slices.Contains(requiredFlags, word) || slices.Contains(optionalFlags, word):
			i++
		}
	}
	return false
}

func badArgs(detail string) error { return errors.New("the runner arguments are wrong: " + detail) }

func parseBuiltin(args []string) (builtinRun, error) {
	var run builtinRun
	if !supportedContract(args) {
		return run, errors.New("gx was updated while this session ran. Run the command again.")
	}
	if args[0] != "run" {
		return run, badArgs("the first word after the subcommand is not run")
	}
	run.flags = make(map[string]string)
	var separated bool
	for i := 1; i < len(args); i++ {
		flag := args[i]
		if flag == "--" {
			if len(args)-i != 2 {
				return run, badArgs("the command must follow -- as exactly one word")
			}
			separated = true
			run.command = args[i+1]
			break
		}
		if !slices.Contains(requiredFlags, flag) && !slices.Contains(optionalFlags, flag) {
			return run, badArgs("an unknown flag is given")
		}
		i++
		if i == len(args) {
			if flag == "--env" || flag == "--profile" {
				return run, badArgs(flag + " needs a name")
			}
			return run, badArgs(flag + " needs a value")
		}
		value := args[i]
		switch flag {
		case "--env":
			run.env = append(run.env, value)
		case "--include", "--bring-back":
			if err := validateRepoPath(value); err != nil {
				return run, badArgs(flag + ": " + err.Error())
			}
			if flag == "--include" {
				run.include = append(run.include, value)
			} else {
				run.bringBack = append(run.bringBack, value)
			}
		default:
			if _, present := run.flags[flag]; present {
				return run, badArgs(flag + " is given twice")
			}
			run.flags[flag] = value
			if flag == "--profile" {
				start := i + 1
				for i+1 < len(args) && args[i+1] != "--" && args[i+1] != "--env" {
					i++
				}
				run.profileArgs = args[start : i+1]
			}
		}
	}
	if !separated {
		return run, badArgs("the command after -- is missing")
	}
	for _, key := range requiredFlags {
		if _, ok := run.flags[key]; !ok {
			return run, badArgs(key + " is missing")
		}
	}
	if mode := run.flags["--mode"]; mode != "remote" && mode != "isolated" {
		return run, badArgs("--mode is not remote or isolated")
	}
	for _, key := range []string{"--root", "--cwd", "--state"} {
		if !filepath.IsAbs(run.flags[key]) {
			return run, badArgs(key + " is not an absolute path")
		}
	}
	if !lowerHex(filepath.Base(run.flags["--state"]), 16) {
		return run, badArgs("the state folder name is not a 16-digit lowercase hex repo key")
	}
	for _, key := range []string{"--team", "--project", "--team-slug", "--project-name", "--user-id"} {
		if v := run.flags[key]; len(v) == 0 || len(v) > 256 {
			return run, badArgs(key + " is empty or too long")
		}
	}
	if !lowerHex(run.flags["--token-sha256"], 64) {
		return run, badArgs("--token-sha256 is not 64 lowercase hex digits")
	}
	for _, field := range []struct {
		key, detail string
		min, max    int64
	}{
		{"--grace-ms", "is not a whole number of milliseconds", 0, 1<<63 - 1},
		{"--timeout-ms", "is not a whole number of milliseconds above 0", 1, 1<<63 - 1},
		{"--vcpus", "is not a whole number from 1 to 255", 1, 255},
	} {
		if v, ok := run.flags[field.key]; ok {
			// fx accepts separators between decimal digits, including repeated ones.
			digits := strings.TrimPrefix(strings.TrimPrefix(v, "-"), "+")
			if len(digits) > 0 && digits[0] >= '0' && digits[0] <= '9' && digits[len(digits)-1] >= '0' && digits[len(digits)-1] <= '9' {
				v = strings.ReplaceAll(v, "_", "")
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < field.min || n > field.max {
				return run, badArgs(field.key + " " + field.detail)
			}
		}
	}
	if run.command == "" {
		return run, badArgs("the command is empty")
	}
	if v, ok := run.flags["--profile"]; ok && v == "" {
		return run, badArgs("--profile needs a name")
	}
	for _, name := range run.env {
		if name == "" || strings.Contains(name, "=") {
			return run, badArgs("--env needs a name without =")
		}
	}
	return run, nil
}

func lowerHex(value string, size int) bool {
	if len(value) != size {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func validateRepoPath(path string) error {
	switch {
	case path == "":
		return errors.New("must not be empty")
	case len(path) > 1024:
		return errors.New("longer than 1024 bytes")
	case strings.HasPrefix(path, "/"):
		return errors.New("must be a relative path")
	case strings.HasSuffix(path, "/"):
		return errors.New("must not end with /")
	}
	for _, part := range strings.Split(path, "/") {
		switch {
		case part == "":
			return errors.New("must not contain empty segments")
		case part == "." || part == "..":
			return fmt.Errorf("must not contain %s segments", part)
		case strings.EqualFold(part, ".git"):
			return errors.New("must not contain a .git component")
		}
	}
	return nil
}

// RunBuiltin is the private child-process entry point. A refusal before the
// remote command starts has exit status 125, including a changed login.
func RunBuiltin(args []string, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runBuiltin(ctx, args, os.Stdout, stderr)
}

func runBuiltin(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	run, err := parseBuiltin(args)
	if err == nil {
		var client persistentSandbox
		client, err = run.openSandbox()
		if err == nil {
			defer client.dir.Close()
			if run.flags["--mode"] == "remote" {
				return client.runRemote(ctx, run, stdout, stderr)
			}
			err = errors.New("the command requires the isolated runner, which is unavailable")
		}
	}
	fmt.Fprintln(stderr, "gx: did not run:", err)
	return 125
}

func (r builtinRun) openSandbox() (persistentSandbox, error) {
	login, err := loadVercelLogin(time.Now())
	expected, _ := hex.DecodeString(r.flags["--token-sha256"])
	actual := sha256.Sum256([]byte(login.token))
	if err != nil || subtle.ConstantTimeCompare(actual[:], expected) != 1 {
		return persistentSandbox{}, errors.New("the Vercel login changed during the call")
	}
	if r.flags["--mode"] == "isolated" {
		if argument, ok := unknownNetworkArgument(r.profileArgs); ok {
			return persistentSandbox{}, fmt.Errorf("profile %s has an unknown argument %s", gateway.SafeLine(r.flags["--profile"]), gateway.SafeLine(argument))
		}
	}
	state := r.flags["--state"]
	var dir *os.File
	parent, err := safepath.Open(filepath.Dir(state), true)
	if err == nil {
		defer parent.Close()
		dir, err = consentDir(parent, filepath.Base(state))
	}
	if err != nil {
		detail := "AccessDenied"
		if errors.Is(err, os.ErrNotExist) {
			detail = "FileNotFound"
		}
		return persistentSandbox{}, errors.New("the runner state folder could not be opened: " + detail)
	}
	cpus, _ := strconv.Atoi(strings.ReplaceAll(r.flags["--vcpus"], "_", ""))
	return persistentSandbox{login: login, team: r.flags["--team"], project: r.flags["--project"], vcpus: cpus, dir: dir}, nil
}

// Isolated profiles either select a network mode or list allowed domains.
func unknownNetworkArgument(args []string) (string, bool) {
	var mode, domains bool
	for len(args) > 0 {
		flag := args[0]
		if len(args) < 2 {
			return flag, true
		}
		value := args[1]
		switch flag {
		case "--network":
			if mode || domains {
				return flag, true
			}
			if value != "deny-all" && value != "allow-all" {
				return value, true
			}
			mode = true
		case "--allow-domain":
			if mode || value == "" {
				return flag, true
			}
			domains = true
		default:
			return flag, true
		}
		args = args[2:]
	}
	return "", false
}
