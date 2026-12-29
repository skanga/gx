package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"gx/internal/profile"
	"gx/schemas"
)

const completionUsage = "gx completion bash|zsh|fish"

// The adapters pass individual shell words as arguments. Only candidates from
// the CLI vocabulary are returned. Looking up completions never opens a session.
var completionScripts = map[string]string{
	"bash": `_gx_complete() {
    local candidate i current='' word prefix='' after_equal=0
    local -a prior
    prior=()
    for (( i=1; i<=COMP_CWORD; i++ )); do
        word="${COMP_WORDS[i]}"
        if [[ "$word" == '=' ]]; then
            current+='='
            after_equal=1
            prefix="$current"
        elif (( after_equal )); then
            current+="$word"
            after_equal=0
        else
            (( i > 1 )) && prior+=("$current")
            current="$word"
            prefix=''
        fi
    done
    COMPREPLY=()
    while IFS= read -r candidate; do
        COMPREPLY+=("${candidate#"$prefix"}")
    done < <(_gx_words ${prior[@]+"${prior[@]}"} "$current")
}
complete -o default -F _gx_complete gx
`,
	"zsh": `_gx_complete() {
    local -a prior candidates
    if (( CURRENT > 2 )); then
        prior=("${(@)words[2,CURRENT-1]}")
    fi
    candidates=("${(@f)$(_gx_words "${prior[@]}" "$PREFIX")}")
    if [[ -n "$candidates[1]" ]]; then
        compadd -- "${candidates[@]}"
    else
        _files
    fi
}
compdef _gx_complete gx
`,
	"fish": `function __gx_complete
    set -l prior (commandline -opc)
    set -e prior[1]
    set -l current (commandline -ct)
    _gx_words $prior "$current"
end
complete -c gx -a '(__gx_complete)'
`,
}

func (catalog commandCatalog) shellCompletion(cli *flag.FlagSet, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "--words" {
		for _, candidate := range catalog.completionWords(cli, args[1:]) {
			if _, err := fmt.Fprintln(out, candidate); err != nil {
				return err
			}
		}
		return nil
	}
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		_, err := fmt.Fprintln(out, `gx completion

Print a shell completion script

Usage:
  gx completion bash|zsh|fish

Commands:
  bash  Load it with: eval "$(gx completion bash)"
  zsh   Load it after compinit with: source <(gx completion zsh)
  fish  Load it with: gx completion fish | source

Add the load line to ~/.bashrc, ~/.zshrc, or ~/.config/fish/config.fish to keep it in new shells.
Tab completes commands, flags, setting keys after gx config get, set, and unset, and fixed flag values.`)
		return err
	}
	if len(args) == 1 {
		if adapter, ok := completionScripts[args[0]]; ok {
			_, err := io.WriteString(out, catalog.standaloneCompletion(cli, args[0])+adapter)
			return err
		}
		fmt.Fprintf(os.Stderr, "gx completion: %s; choose bash, zsh, or fish\n", unknownName("shell", args[0], ""))
	}
	fmt.Fprintln(os.Stderr, "usage:", completionUsage)
	return errors.Join(errReported, &usageError{completionUsage})
}

var completionCommands = map[string]string{
	"":      "help ask pr issue acp hook hooks login logout mcp mod models provider session sessions teams usage credits balance doctor status permissions completion config workspace slack upgrade update",
	"login": "vercel google codex grok copilot anthropic", "logout": "vercel google codex grok",
	"mod":  "list show add update enable disable remove",
	"hook": "list ls show trust untrust enable disable test log", "hooks": "list ls show trust untrust enable disable test log",
	"mcp": "list show add remove login logout approve reject call", "mcp call": "list search help", "mcp add": "slack",
	"config": "list get set unset schema",
	"slack":  "install status refresh", "workspace": "list add remove clear", "provider": "chat codex gateway google grok copilot anthropic", "completion": "bash zsh fish", "models": "ls", "sessions": "ls convert",
	"session": "last resume fork recover", "session resume": "last", "session fork": "last",
}

var completionFlags = map[string]string{
	"pr": workflowFlags + " --create --help", "issue": workflowFlags + " --create --help",
	"hook list": "--json", "hook show": "--json", "hook trust": "--json", "hook untrust": "--json", "hook enable": "--json", "hook disable": "--json",
	"hook log":  "--limit --json --help",
	"hook test": "--input --json --match",
	"acp":       acpFlags,
	"login":     "--api-key --help", "login vercel": "--api-key --help", "login google": "--api-key", "logout": "--help --disconnect", "logout google": "--disconnect",
	"mod update": "--yes", "mod add": "--yes", "mod show": "--json",
	"mod list":  "--json",
	"workspace": "--json --help", "workspace list": "--json", "workspace add": "--json", "workspace remove": "--json", "workspace clear": "--json", "config schema": "--project",
	"mcp add": "--env --global --header --help --no-login --project", "mcp remove": "--global --help --project",
	"mcp login": "--help --no-browser", "mcp logout": "--help", "mcp show": "--help --json", "mcp list": "--help --json", "mcp approve": "--help --all",
	"session": "--help --id --json --tail", "session last": "--help --json --tail",
	"session fork": "--id --json", "session recover": "--id --json", "sessions convert": "--json", "sessions": "--all --cursor --help --json --limit --live",
	"upgrade": "--channel --json --help", "update": "--channel --json --help", "slack": "--help --json", "slack install": "--help --json", "slack refresh": "--help --json", "slack status": "--help --json", "usage": "--period --json --help", "teams": "--help", "credits": "--help --json", "balance": "--help --json", "doctor": "--deep --fix --help --json", "status": "--help --json", "models": "--help --json", "completion": "--help", "permissions": "--help --json",
}

var completionValues = map[string]string{
	"profile": "", "instances": "", "env": "", "header": "", "log-file": "",
	"context-limit": "", "tool-placement": "", "config": "", "provider-order": "", "add-dir": "", "base-url": "", "cursor": "", "effort": "", "id": "", "image": "", "input": "", "match": "", "limit": "", "model": "",
	"channel": "stable dev", "period": "today 7d month", "mode": "ask auto full-access", "permission-mode": "ask auto full-access", "provider": "chat codex gateway google grok copilot anthropic",
	"r": "last", "resume": "last", "system": "", "tail": "", "timeout": "",
}

const configBoolKeys = "auto_upgrade cache_warming collapse_tool_calls context experimental.hooks experimental.monitor experimental.sandbox_execution fast_mode message_background prompt_history.enabled provider_strict rex_resume_rule rex_session_rename session_titles slash_menu_categories sound.attention_required sound.max sound.turn_end status_line.context status_line.session status_line.workspace ultrafast_mode"

func configKeys(writable bool) []string {
	keys := strings.Fields(configBoolKeys)
	keys = append(keys, profile.SandboxTeam, profile.SandboxProject, "effort", "theme", profile.UpdateChannel, profile.StepSetting, profile.ToolBytesSetting, profile.CompactSetting)
	for _, tool := range schemas.PropertyNames(false, "tool_placement") {
		keys = append(keys, "tool_placement."+tool)
	}
	if !writable {
		for _, name := range strings.Fields(completionCommands["provider"]) {
			keys = append(keys, "models."+name)
		}
		for k := range inspectedSettings {
			keys = append(keys, k)
		}
		keys = append(keys, profile.ReviewModelSetting, "experimental", profile.WorkspaceCaptureSetting, profile.CredentialSource, "prompt_history", "context_limits", "model", "codex_model", "grok_model", "models", "provider", "provider_order", "shortcuts", "skill_symlink_authorities", "sound", "status_line", "tool_placement")
		for _, name := range schemas.PropertyNames(false, "context_limits") {
			keys = append(keys, "context_limits."+name)
		}
	}
	return keys
}

func (catalog commandCatalog) completionArguments(path string) []string {
	switch path {
	case "config get":
		return configKeys(false)
	case "config set", "config unset":
		return configKeys(true)
	}
	if key, ok := strings.CutPrefix(path, "config set "); ok {
		switch {
		case slices.Contains(strings.Fields(configBoolKeys), key):
			return []string{"false", "true"}
		case strings.HasPrefix(key, "tool_placement."):
			return []string{"direct", "toolbox"}
		case key == "effort":
			return strings.Fields("auto none minimal low medium high xhigh max")
		case key == profile.UpdateChannel:
			return []string{"stable", "dev"}
		case key == "theme":
			return profile.BuiltinThemeNames()
		}
	}
	words := strings.Fields(completionCommands[path])
	if path == "" && !catalog.mods {
		words = slices.DeleteFunc(words, func(word string) bool { return word == "mod" })
	}
	return words
}

// The last word is always the text under the cursor, including an empty word
// after a space. Earlier words select the command and consume flag arguments.
func (catalog commandCatalog) completionWords(cli *flag.FlagSet, words []string) []string {
	if len(words) == 0 {
		return nil
	}
	path, pending := "", ""
	positional := false
	for _, word := range words[:len(words)-1] {
		if pending != "" {
			pending = ""
			continue
		}
		if word == "--" {
			return nil
		}
		if strings.HasPrefix(word, "-") {
			name, _, attached := strings.Cut(strings.TrimLeft(word, "-"), "=")
			if _, ok := completionValues[name]; ok && !attached {
				pending = name
			}
			continue
		}
		if !positional && slices.Contains(catalog.completionArguments(path), word) {
			path = strings.TrimSpace(path + " " + word)
		} else {
			positional = true
		}
	}
	current := words[len(words)-1]
	var candidates []string
	switch {
	case pending != "":
		candidates = strings.Fields(completionValues[pending])
	case strings.HasPrefix(current, "-"):
		if prefix, _, ok := strings.Cut(current, "="); ok {
			for _, value := range strings.Fields(completionValues[strings.TrimLeft(prefix, "-")]) {
				candidates = append(candidates, prefix+"="+value)
			}
			break
		}
		switch path {
		case "", "session resume", "session resume last", "ask":
			if path == "" && !positional {
				candidates = append(candidates, "--version", "-v")
			}
			cli.VisitAll(func(f *flag.Flag) {
				if path == "ask" && !askFlagAfterCommand(f.Name) {
					return
				}
				name := "--" + f.Name
				if len(f.Name) == 1 {
					name = "-" + f.Name
				}
				candidates = append(candidates, name)
			})
			if path == "ask" {
				ask := flag.NewFlagSet("ask", flag.ContinueOnError)
				var opts askOptions
				opts.flags(ask)
				ask.VisitAll(func(f *flag.Flag) { candidates = append(candidates, "--"+f.Name) })
			}
			candidates = append(candidates, "--help")
		default:
			parent := path
			if verb, ok := strings.CutPrefix(path, "hooks "); ok {
				parent = "hook " + verb
			}
			switch parent {
			case "hook ls":
				parent = "hook list"
			case "sessions ls", "models ls":
				parent = strings.TrimSuffix(parent, " ls")
			}
			if path == "session fork last" {
				parent = "session fork"
			}
			if path == "config schema" {
				candidates = []string{"--project", "--help"}
			} else if strings.HasPrefix(path+" ", "config set ") || strings.HasPrefix(path+" ", "config unset ") {
				candidates = strings.Fields("--global --json --help")
			} else if path == "config" || strings.HasPrefix(path, "config ") {
				candidates = strings.Fields("--global --workspace --json --show-origin --help")
			} else {
				candidates = append(strings.Fields(completionFlags[parent]), "--help")
			}
		}
	case !positional:
		candidates = catalog.completionArguments(path)
	}
	var matches []string
	for _, v := range candidates {
		if strings.HasPrefix(v, current) {
			matches = append(matches, v)
		}
	}
	slices.Sort(matches)
	return slices.Compact(matches)
}
