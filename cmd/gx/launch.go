package main

import (
	"flag"
	"fmt"
	"slices"
	"strings"

	"gx/internal/profile"
)

// Use one profile snapshot for parsing, typo suggestions, help and completion.
type commandCatalog struct {
	mods bool
}

const resumeUsage = "gx session resume [last|<id>|<folder>] | -r, --resume [last|<id>|<folder>] | --continue | -c"
const resumeHelp = "gx --resume\n\nContinue a saved interactive session.\n\n" + resumeUsage + "\n\nUse -r or --resume alone to choose a session. Use last for the most recently active session, or give its ID or absolute session folder. Use -c to continue the last session you worked in interactively in this workspace."

// Resume diagnostics already include the command or usage prefix.
type resumeDiagnostic struct{ *usageError }

func (d resumeDiagnostic) Unwrap() error { return d.usageError }

func resumeTarget(raw string) (string, error) {
	value := strings.Trim(raw, " \t\r\n")
	if value == "" {
		return "", resumeDiagnostic{&usageError{"usage: " + resumeUsage}}
	}
	return value, nil
}

type launchOptions struct {
	restartFlags []string
	helpText     string
	prompt       string
	resumeID     string
	resumeLast   bool
	resume       bool
	remembered   bool
	pick         bool
}

const globalLaunchUsage = "usage: gx [--context-limit <spec>] [--add-dir <path>] [--no-additional-dirs] [--tool-placement <spec>] [--provider <name>] [--provider-order <a,b,...>] [--provider-strict|--no-provider-strict] [--model <id>] [--effort <level>] [--fast|--no-fast] [--ultrafast|--no-ultrafast] [--permission-mode <mode>] [--ask] [--auto] [--full-access] [--yolo] [--profile <name>] [--instances <n>] <command>"

func launchOverrideError(message string) error {
	return &usageError{message + "\n" + globalLaunchUsage}
}

// Use the launch diagnostics for both separate and equals-form values.
func setLaunchFlag(cli *flag.FlagSet, key, value string) error {
	switch key {
	case "add-dir":
		if value == "" {
			return launchOverrideError("--add-dir requires a directory path")
		}
	case "model":
		if strings.TrimSpace(value) == "" {
			return launchOverrideError("--model requires a model id")
		}
	case "provider":
		if !profile.ValidProviderName(value) {
			return launchOverrideError("--provider accepts gateway, google, codex, grok, or a configured provider name")
		}
	case "profile":
		if value == "" {
			return launchOverrideError("--profile requires a profile name")
		}
		if !profile.ValidAgentProfileName(value) {
			return launchOverrideError("--profile names use lowercase letters, digits, '-', or '_'")
		}
	case "permission-mode", "mode":
		value = profile.CanonicalPermissionMode(value)
		if value == "" {
			return launchOverrideError("--" + key + " accepts ask, auto, or full-access")
		}
	}
	if err := cli.Set(key, value); err != nil {
		message := err.Error()
		switch key {
		case "context-limit":
			message = "invalid global launch option: " + message
		case "effort":
			message = "--effort value is not a valid reasoning effort"
		case "provider-order":
			message = "--provider-order accepts comma-separated provider slugs (letters, digits, '-')"
		}
		return launchOverrideError(message)
	}
	return nil
}

// parseLaunch leaves command-specific arguments for the command, but accepts
// launch flags on either side of a single interactive prompt.
func (catalog commandCatalog) parseLaunch(cli *flag.FlagSet, args []string) (launchOptions, []string, error) {
	var launch launchOptions
	literal := false
	var command []string
	for i := 0; i < len(args); i++ {
		word := args[i]
		if !literal && word == "--" {
			literal = true
			continue
		}
		if !literal && strings.HasPrefix(word, "-") && word != "-" {
			if word == "--version" || word == "-v" {
				if launch.resume || launch.prompt != "" || len(command) != 0 {
					return launch, nil, launchOverrideError(unknownFlag(word, nil).Error())
				}
				command = args[i:]
				break
			}
			if word == "--help" || word == "-h" || word == "-help" {
				if launch.prompt != "" {
					return launch, nil, launchOverrideError(unknownFlag(word, nil).Error())
				}
				if len(command) > 0 {
					launch.helpText = sessionGuide
				} else if launch.resume {
					launch.helpText = resumeHelp
				} else {
					return launch, nil, flag.ErrHelp
				}
				break
			}
			if strings.HasPrefix(word, "--resume-") {
				if word == "--resume-last" {
					return launch, nil, &usageError{"--resume-last was removed; use gx --resume last"}
				}
				return launch, nil, &usageError{"--resume-<id> was removed; use gx --resume <id>"}
			}
			key, value, assigned := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(word, "-"), "-"), "=")
			switch key {
			case "r", "resume", "c", "continue":
				if launch.resume || len(command) > 0 {
					return launch, nil, launchOverrideError(unknownFlag(word, nil).Error())
				}
				launch.resume = true
				launch.remembered = key == "c" || key == "continue"
				if launch.remembered && assigned {
					name, _, _ := strings.Cut(word, "=")
					return launch, nil, launchOverrideError(name + " doesn't take a value")
				}
				if !assigned && !launch.remembered && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") && args[i+1] != "-h" {
					i++
					value, assigned = args[i], true
				}
				if assigned {
					target, err := resumeTarget(value)
					if err != nil {
						return launch, nil, err
					}
					launch.resumeID = target
				} else {
					launch.pick = word == "-r" || word == "--resume"
				}
				continue
			}
			if launch.prompt == "" && !launch.resume && len(command) == 0 && (word == "-p" || word == "--print" || strings.HasPrefix(word, "--print=")) {
				name, _, _ := strings.Cut(word, "=")
				if !assigned && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					value = args[i+1]
				}
				if value == "" {
					value = "<prompt>"
				}
				return launch, nil, &usageError{fmt.Sprintf("%s isn't a gx flag; to run one request and exit, use gx ask %q", name, value)}
			}
			f := cli.Lookup(key)
			if f == nil {
				// Keep the gx mode alias from masking typos of --model.
				names := slices.DeleteFunc(registeredFlags(cli), func(s string) bool { return s == "--mode" })
				return launch, nil, launchOverrideError(unknownFlag(word, append(names, "--version", "-v")).Error())
			}
			start := i
			name, _, _ := strings.Cut(word, "=")
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
				if assigned {
					return launch, nil, launchOverrideError(name + " doesn't take a value")
				}
				value = "true"
			} else if !assigned {
				if i+1 == len(args) {
					return launch, nil, launchOverrideError(name + " needs a value")
				}
				i++
				value = args[i]
			}
			if err := setLaunchFlag(cli, key, value); err != nil {
				return launch, nil, err
			}
			if key != "instances" {
				launch.restartFlags = append(launch.restartFlags, args[start:i+1]...)
			}

			continue
		}
		// Only session resume continues through this parser after its verb.
		if len(command) != 0 {
			return launch, nil, resumeDiagnostic{&usageError{"usage: " + resumeUsage}}
		}
		if launch.prompt == "" && !launch.resume && !literal {
			if word == "session" && i+1 < len(args) && args[i+1] == "resume" {
				command = []string{"session", "resume"}
				i++
				if i+1 < len(args) {
					next := args[i+1]
					switch next {
					case "--id":
						return launch, nil, resumeDiagnostic{&usageError{"gx session resume: --id was removed; use gx session resume <id>"}}
					case "--resume":
						return launch, nil, resumeDiagnostic{&usageError{"gx session resume: --resume --last was removed; use gx session resume last"}}
					}
					if !strings.HasPrefix(next, "--") && next != "-h" && !(strings.HasPrefix(next, "-") && cli.Lookup(strings.TrimPrefix(next, "-")) != nil) {
						target, err := resumeTarget(next)
						if err != nil {
							return launch, nil, err
						}
						command = append(command, target)
						i++
					}
				}
				continue
			}
			switch word {
			case "resume":
				return launch, nil, &usageError{"gx resume was removed; use gx --resume [last|<id>] or gx session resume [last|<id>]"}
			case "setup":
				return launch, nil, &usageError{"gx setup was removed; use gx login vercel --api-key"}
			case "mod", "mods":
				if catalog.mods {
					command = args[i:]
				}
			case "replay", "pr", "issue", "hook", "hooks", "acp", "mcp", "models", "session", "sessions", "login", "logout", "help", "completion", "permissions", "config", "provider", "status", "doctor", "workspace", "credits", "balance", "teams", "usage", "slack", "upgrade", "update":
				command = args[i:]
			}
			if command != nil {
				break
			}
			if suggested := catalog.launchSuggestion(word); suggested != "" && suggested != word {
				return launch, nil, unknownName("command", word, suggested)
			}

		}
		if launch.prompt != "" {
			if launch.resume {
				return launch, nil, resumeDiagnostic{&usageError{"usage: " + resumeUsage}}
			}
			return launch, nil, unquotedPromptError(cli, launch.prompt, args[i:], literal)
		}
		if strings.TrimSpace(word) == "" {
			return launch, nil, &usageError{"the prompt is empty"}
		}
		launch.prompt = word
	}
	return launch, command, cli.Parse(nil)
}

// Find the ask verb after global options, treating option values and literal
// prompts as data even when they spell a command.
func askCommandIndex(cli *flag.FlagSet, args []string) int {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "ask" {
			return i
		}
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			return -1
		}
		key, _, attached := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		f := cli.Lookup(key)
		if f == nil {
			return -1
		}
		boolean, ok := f.Value.(interface{ IsBoolFlag() bool })
		if !attached && (!ok || !boolean.IsBoolFlag()) {
			i++
		}
	}
	return -1
}

// Reject agent options before an unrelated command can change persistent state.
func rejectAgentFlags(cli *flag.FlagSet, fast, ultra, strict *bool) error {
	var flags []string
	cli.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mode", "ask", "auto", "yolo", "full-access":
			flags = append(flags, "permission-mode")
		default:
			flags = append(flags, f.Name)
		}
	})
	usage := func(key string) error {
		return &usageError{"agent-run flags such as --" + key + " apply to a session and to gx ask, gx pr, gx issue, and gx acp"}
	}
	for _, key := range []string{"permission-mode", "provider", "model", "effort"} {
		if slices.Contains(flags, key) {
			return usage(key)
		}
	}
	toggle := func(key string, enabled bool) error {
		if !enabled {
			key = "no-" + key
		}
		return usage(key)
	}
	if fast != nil {
		return toggle("fast", *fast)
	}
	if ultra != nil {
		return toggle("ultrafast", *ultra)
	}
	if slices.Contains(flags, "provider-order") {
		return usage("provider-order")
	}
	if strict != nil {
		return toggle("provider-strict", *strict)
	}
	return nil
}

// Collect the remaining prompt words without applying any more launch flags.
func unquotedPromptError(cli *flag.FlagSet, first string, rest []string, literal bool) error {
	words := []string{first}
	for i := 0; i < len(rest); i++ {
		word := rest[i]
		if literal || !strings.HasPrefix(word, "-") || word == "-" {
			words = append(words, word)
			continue
		}
		if word == "--" {
			literal = true
			continue
		}
		name, _, assigned := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(word, "-"), "-"), "=")
		f := cli.Lookup(name)
		if f == nil {
			break
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !assigned && (!ok || !b.IsBoolFlag()) {
			i++
		}
	}
	return &usageError{fmt.Sprintf("put the prompt in quotes: gx %q", strings.Join(words, " "))}
}
