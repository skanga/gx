// The direct forms below implement a subset of fx command_effect.zig.
// Each returns a complete argv. The shell never reinterprets these words.
package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

func commandWords(command string) []string {
	if len(command) > 8192 || strings.ContainsAny(command, "\n\r\x00") {
		return nil
	}
	// stdout and stderr already go into the same tool result.
	command = strings.TrimRight(command, " \t")
	if strings.HasSuffix(command, " 2>&1") {
		command = strings.TrimSuffix(command, " 2>&1")
	}
	return literalWords(command, false)
}

// Branch evidence may contain Unicode and punctuation outside the routine
// command allowlist. Keep those extra characters out of direct execution.
func literalWords(command string, branchEvidence bool) []string {
	var words []string
	var word strings.Builder
	var quote rune
	started := false
	for _, c := range command {
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if quote == '"' && strings.ContainsRune("$`\\", c) {
				return nil
			}
			word.WriteRune(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			started = true
		case ' ', '\t':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			ordinary := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("/._=+:%,-", c)
			extra := branchEvidence && (c >= 128 || c == '@' || c == '#' && started)
			if !ordinary && !extra {
				return nil
			}
			started = true
			word.WriteRune(c)
		}
	}
	if quote != 0 {
		return nil
	}
	if started {
		words = append(words, word.String())
	}
	return words
}
func within(s string, limit int) bool {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n <= limit
}
func flagsAllowed(args []string, allowed ...string) bool {
	for _, arg := range args {
		if !slices.Contains(allowed, arg) {
			return false
		}
	}
	return true
}
func shortFlags(word, allowed string) bool {
	return len(word) > 1 && word[0] == '-' && strings.Trim(word[1:], allowed) == ""
}

func directCommand(command, cwd string) []string {
	words := commandWords(command)
	if len(words) == 0 {
		return nil
	}
	name, args := words[0], words[1:]
	if name == "pwd" && (len(args) == 0 || slices.Equal(args, []string{"-P"})) {
		return []string{"pwd"}
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	switch name {
	case "git":
		return gitCommand(args)
	case "ls":
		argv := []string{"/bin/ls", "-q"}
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			flag := args[0]
			args = args[1:]
			if flag == "--" {
				break
			}
			if !shortFlags(flag, "1aAdFlnp") {
				return nil
			}
			argv = append(argv, strings.ReplaceAll(flag, "l", "n"))
		}
		if len(args) > 64 {
			return nil
		}
		return append(append(argv, "--"), args...)
	case "cat":
		if len(args) == 0 {
			return []string{"/bin/cat"}
		}
	case "wc":
		for _, arg := range args {
			if !shortFlags(arg, "Lclmw") {
				return nil
			}
		}
		return append([]string{"/usr/bin/wc"}, args...)
	case "head", "tail":
		if len(args) == 0 || len(args) == 2 && args[0] == "-n" && within(args[1], 10000) {
			return append([]string{"/usr/bin/" + name}, args...)
		}
	case "grep":
		argv := []string{"/usr/bin/grep"}
		for len(args) > 1 {
			arg := args[0]
			args = args[1:]
			if arg == "--" {
				break
			}
			if !shortFlags(arg, "EFinv") {
				return nil
			}
			argv = append(argv, arg)
		}
		if len(args) == 1 {
			return append(argv, "--", args[0])
		}
	case "printf":
		if simplePrintf(args) {
			return append([]string{"/usr/bin/printf"}, args...)
		}
	case "which":
		if len(args) == 0 {
			return nil
		}
		for _, arg := range args {
			if arg == "" || strings.HasPrefix(arg, "-") {
				return nil
			}
		}
		return append([]string{"/usr/bin/which"}, args...)
	default:
		return projectCommand(name, args, cwd)
	}
	return nil
}
func simplePrintf(args []string) bool {
	if len(args) == 0 || args[0] == "" || args[0][0] == '-' {
		return false
	}
	conversions := 0
	format := args[0]
	for i := 0; i < len(format); i++ {
		if format[i] < 32 || format[i] > 126 {
			return false
		}
		switch format[i] {
		case '%':
			i++
			if i >= len(format) {
				return false
			}
			switch format[i] {
			case 's':
				conversions++
			case '%':
			default:
				return false
			}
		case '\\':
			i++
			if i >= len(format) || format[i] != 'n' {
				return false
			}
		}
	}
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "--") {
			return false
		}
	}
	return conversions == len(args)-1
}
func gitCommand(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	name, args := args[0], args[1:]
	argv := []string{"/usr/bin/git", "--no-pager", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", name}
	switch name {
	case "status":
		if !flagsAllowed(args, "-s", "-b", "--short", "--branch", "--porcelain", "--porcelain=v1", "--untracked-files=no", "--untracked-files=normal", "--untracked-files=all") {
			return nil
		}
		argv = append(argv, "--ignore-submodules=all")
	case "remote":
		if !slices.Equal(args, []string{"-v"}) {
			return nil
		}
	case "worktree":
		if !slices.Equal(args, []string{"list"}) && !slices.Equal(args, []string{"list", "--porcelain"}) {
			return nil
		}
	case "diff", "log":
		argv = append(argv, "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--color=never")
		if name == "log" {
			argv = append(argv, "--max-count=100")
		}
		for len(args) > 0 {
			flag := args[0]
			args = args[1:]
			if flag == "--" {
				break
			}
			if name == "diff" {
				if !flagsAllowed([]string{flag}, "--cached", "--staged", "--stat", "--shortstat", "--numstat", "--name-only", "--name-status", "--check", "--no-renames") {
					return nil
				}
			} else if flag == "-n" && len(args) > 0 && within(args[0], 1000) {
				argv = append(argv, flag, args[0])
				args = args[1:]
				continue
			} else if !(strings.HasPrefix(flag, "--max-count=") && within(strings.TrimPrefix(flag, "--max-count="), 1000)) && !flagsAllowed([]string{flag}, "--oneline", "--stat", "--shortstat", "--name-only", "--name-status", "--no-merges", "--decorate", "--decorate=short", "--decorate=no") {
				return nil
			}
			argv = append(argv, flag)
		}
		if len(args) > 64 {
			return nil
		}
		argv = append(argv, "--")
	default:
		return nil
	}
	return append(argv, args...)
}

// Resolve a small set of repository-defined test/build commands to the same
// system installation the caller would use. User or workspace shims need review.
func projectCommand(name string, args []string, cwd string) []string {
	var manifest string
	version := slices.Equal(args, []string{"-v"}) || slices.Equal(args, []string{"--version"})
	switch name {
	case "node":
		if !version {
			return nil
		}
	case "npm", "pnpm", "yarn", "bun":
		if !version {
			if !slices.Equal(args, []string{"test"}) && !slices.Equal(args, []string{"run", "build"}) && !slices.Equal(args, []string{"run", "lint"}) {
				return nil
			}
			manifest = "package.json"
		}
	case "zig":
		if !slices.Equal(args, []string{"build"}) && !slices.Equal(args, []string{"build", "test"}) {
			return nil
		}
		manifest = "build.zig"
	default:
		return nil
	}
	if manifest != "" {
		info, err := os.Lstat(filepath.Join(cwd, manifest))
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
	}
	found, err := exec.LookPath(name)
	if err != nil {
		return nil
	}
	for _, base := range []string{"/usr/local/bin", "/usr/bin", "/bin"} {
		path := filepath.Join(base, name)
		if path != found {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !strings.HasPrefix(resolved, "/usr/") {
			return nil
		}
		return append([]string{path}, args...)
	}
	return nil
}
