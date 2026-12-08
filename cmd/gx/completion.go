package main

import (
	"flag"
	"fmt"
	"io"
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
    local candidate i current="${COMP_WORDS[COMP_CWORD]}"
    local -a prior
    prior=()
    for (( i=1; i<COMP_CWORD; i++ )); do
        [[ "${COMP_WORDS[i]}" == '=' ]] || prior+=("${COMP_WORDS[i]}")
    done
    [[ "$current" == '=' ]] && current=''
    COMPREPLY=()
    while IFS= read -r candidate; do
        COMPREPLY+=("$candidate")
    done < <(command gx completion --words "${prior[@]}" "$current")
}
complete -o default -F _gx_complete gx
`,
	"zsh": `_gx_complete() {
    local -a prior candidates
    if (( CURRENT > 2 )); then
        prior=("${(@)words[2,CURRENT-1]}")
    fi
    candidates=("${(@f)$(command gx completion --words "${prior[@]}" "$PREFIX")}")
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
    command gx completion --words $prior "$current"
end
complete -c gx -a '(__gx_complete)'
`,
}

func shellCompletion(cli *flag.FlagSet, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "--words" {
		for _, candidate := range completionWords(cli, args[1:]) {
			if _, err := fmt.Fprintln(out, candidate); err != nil {
				return err
			}
		}
		return nil
	}
	if len(args) == 1 {
		if script, ok := completionScripts[args[0]]; ok {
			_, err := io.WriteString(out, script)
			return err
		}
		if args[0] == "-h" || args[0] == "--help" {
			_, err := fmt.Fprintln(out, completionUsage+"\nBash: eval \"$(gx completion bash)\"\nZsh (after compinit): source <(gx completion zsh)\nFish: gx completion fish | source")
			return err
		}
	}
	if len(args) == 1 {
		if strings.HasPrefix(args[0], "-") {
			return unknownFlag(args[0], []string{"--help", "-h"})
		}
		if nearest := nearestName(args[0], strings.Fields(completionCommands["completion"]), 2); nearest != "" {
			return unknownName("shell", args[0], nearest)
		}
	}
	return fmt.Errorf("usage: %s", completionUsage)
}

var completionCommands = map[string]string{
	"":      "help ask pr issue acp hook hooks login logout mcp mod mods models provider session sessions teams usage credits balance doctor status permissions completion config workspace slack upgrade update",
	"login": "codex vercel google grok", "logout": "codex vercel google grok",
	"mod": "list ls show add update enable disable remove on off rm", "mods": "list ls show add update enable disable remove on off rm",
	"hook": "list ls show trust untrust enable disable test log", "hooks": "list ls show trust untrust enable disable test log",
	"mcp": "list show approve reject add remove login logout call", "mcp call": "list search help",
	"config": "list get set unset schema",
	"slack":  "install status refresh", "workspace": "list add remove clear", "provider": "chat codex gateway google grok", "completion": "bash zsh fish", "models": "ls", "sessions": "ls convert",
	"session": "last resume fork recover", "session resume": "last", "session fork": "last",
}

var completionFlags = map[string]string{
	"pr": workflowFlags + " --create --help", "issue": workflowFlags + " --create --help",
	"hook log": "--limit --json --help", "hooks log": "--limit --json --help",
	"hook test": "--input --json --match", "hooks test": "--input --json --match",
	"acp":   "--provider --model --permission-mode --ask --auto --full-access --yolo --effort --fast --no-fast --ultrafast --no-ultrafast --log-file --help",
	"login": "--api-key --help", "login vercel": "--api-key --help", "login google": "--api-key", "logout": "--help --disconnect", "logout google": "--disconnect",
	"mod update": "--yes", "mods update": "--yes", "mod add": "--yes", "mods add": "--yes", "mod show": "--json", "mods show": "--json",
	"mod list": "--json", "mods list": "--json", "mod ls": "--json", "mods ls": "--json",
	"workspace": "--json --help", "workspace list": "--json", "workspace add": "--json", "workspace remove": "--json", "workspace clear": "--json", "config schema": "--project",
	"mcp add": "--env --global --header --help --no-login --project", "mcp remove": "--global --help --project",
	"mcp login": "--help --no-browser", "mcp logout": "--help", "mcp show": "--help --json", "mcp list": "--help --json", "mcp approve": "--help --all",
	"session": "--help --id --json --tail", "session last": "--help --json --tail",
	"session fork": "--id --json", "session recover": "--id --json", "sessions convert": "--json", "sessions": "--all --cursor --help --json --limit --live",
	"upgrade": "--channel --json --help", "update": "--channel --json --help", "slack install": "--help --json", "slack refresh": "--help --json", "slack status": "--help --json", "usage": "--period --json --help", "teams": "--help", "credits": "--help --json", "balance": "--help --json", "doctor": "--deep --fix --help --json", "status": "--help --json", "models": "--help --json", "completion": "--help", "permissions": "--help --json",
}

var completionValues = map[string]string{
	"context-limit": "", "tool-placement": "", "config": "", "provider-order": "", "add-dir": "", "base-url": "", "cursor": "", "effort": "", "id": "", "image": "", "input": "", "match": "", "limit": "", "model": "",
	"channel": "stable dev", "period": "today 7d month", "mode": "auto ask full-access", "permission-mode": "auto ask full-access", "provider": "chat codex gateway google grok",
	"r": "last", "resume": "last", "system": "", "tail": "", "timeout": "",
}

const configBoolKeys = "auto_upgrade collapse_tool_calls context experimental.hooks experimental.sandbox_execution fast_mode message_background prompt_history.enabled provider_strict rex_resume_rule rex_session_rename session_titles slash_menu_categories sound.attention_required sound.max sound.turn_end status_line.context status_line.session status_line.workspace ultrafast_mode"

func configKeys(writable bool) []string {
	keys := strings.Fields(configBoolKeys)
	keys = append(keys, profile.SandboxTeam, profile.SandboxProject, "effort", "theme", profile.UpdateChannel, profile.StepSetting, profile.ToolBytesSetting, profile.CompactSetting)
	for _, tool := range schemas.PropertyNames(false, "tool_placement") {
		keys = append(keys, "tool_placement."+tool)
	}
	if !writable {
		keys = append(keys, profile.CredentialSource, "context_limits", "model", "codex_model", "grok_model", "models", "provider", "provider_order", "shortcuts", "skill_symlink_authorities", "sound", "status_line", "tool_placement")
		for _, name := range schemas.PropertyNames(false, "context_limits") {
			keys = append(keys, "context_limits."+name)
		}
	}
	return keys
}

func completionArguments(path string) []string {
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
	return strings.Fields(completionCommands[path])
}

// The last word is always the text under the cursor, including an empty word
// after a space. Earlier words select the command and consume flag arguments.
func completionWords(cli *flag.FlagSet, words []string) []string {
	if len(words) == 0 {
		return nil
	}
	path, pending := "", ""
	positional := false
	for i, word := range words[:len(words)-1] {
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
		if word == "ask" && i > 0 && path == "" {
			positional = true
		}
		if !positional && slices.Contains(completionArguments(path), word) {
			path = strings.TrimSpace(path + " " + word)
		} else {
			positional = true
		}
	}
	if positional && (path == "ask" || path == "pr" || path == "issue") {
		return nil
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
			if path == "" && len(words) == 1 {
				candidates = append(candidates, "--version", "-v")
			}
			cli.VisitAll(func(f *flag.Flag) {
				if path == "ask" && (f.Name == "r" || f.Name == "c" || f.Name == "continue" || f.Name == "add-dir" || f.Name == "no-additional-dirs") {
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
			parent := strings.TrimSuffix(path, " ls")
			if path == "session fork last" {
				parent = "session fork"
			}
			if path == "config schema" {
				candidates = []string{"--project", "--help"}
			} else if path == "config" || strings.HasPrefix(path, "config ") {
				candidates = strings.Fields("--global --workspace --json --show-origin --help")
			} else {
				candidates = strings.Fields(completionFlags[parent])
			}
		}
	case !positional:
		candidates = completionArguments(path)
		if path == "" && len(words) > 1 {
			candidates = slices.DeleteFunc(candidates, func(v string) bool { return v == "ask" })
		}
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
