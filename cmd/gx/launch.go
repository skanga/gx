package main

import (
	"flag"
	"fmt"
	"strings"
)

const resumeUsage = "gx session resume [last|<id>|<folder>] | -r, --resume [last|<id>|<folder>] | --continue | -c"
const resumeHelp = "gx --resume\n\nContinue a saved interactive session.\n\n" + resumeUsage + "\n\nUse -r or --resume alone to choose a session. Use last for the most recently active session, or give its ID or absolute session folder. Use -c to continue the last session you worked in interactively in this workspace."

func resumeTarget(raw string) (string, error) {
	value := strings.Trim(raw, " \t\r\n")
	if value == "" {
		return "", &usageError{"usage: " + resumeUsage}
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

func directoryFlagError(key, value string, assigned bool, rest []string) error {
	if key == "no-additional-dirs" && assigned {
		return &usageError{"--no-additional-dirs doesn't take a value"}
	}
	if key == "add-dir" && ((assigned && value == "") || (!assigned && (len(rest) == 0 || rest[0] == ""))) {
		return &usageError{"--add-dir requires a directory path"}
	}
	return nil
}

const globalLaunchUsage = "usage: gx [--context-limit <spec>] [--add-dir <path>] [--no-additional-dirs] [--tool-placement <spec>] [--provider <name>] [--provider-order <a,b,...>] [--provider-strict|--no-provider-strict] [--model <id>] [--effort <level>] [--fast|--no-fast] [--ultrafast|--no-ultrafast] [--permission-mode <mode>] [--ask] [--auto] [--full-access] [--yolo] [--profile <name>] [--instances <n>] <command>"

func launchOverrideError(message string) error {
	return &usageError{message + "\n" + globalLaunchUsage}
}

// parseLaunch leaves command-specific arguments for the command, but accepts
// launch flags on either side of a single interactive prompt.
func parseLaunch(cli *flag.FlagSet, args []string) (launchOptions, []string, error) {
	var launch launchOptions
	var flags []string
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
					return launch, nil, unknownFlag(word, nil)
				}
				command = args[i:]
				break
			}
			if word == "--help" || word == "-h" || word == "-help" {
				if len(command) > 0 {
					launch.helpText = sessionGuide
				} else if launch.resume {
					launch.helpText = resumeHelp
				} else {
					if err := cli.Parse(flags); err != nil {
						return launch, nil, err
					}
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
			key, value, assigned := strings.Cut(strings.TrimLeft(word, "-"), "=")
			if err := directoryFlagError(key, value, assigned, args[i+1:]); err != nil {
				return launch, nil, err
			}
			switch key {
			case "context-limit", "tool-placement":
				start := i
				if !assigned {
					if i+1 == len(args) {
						return launch, nil, launchOverrideError("--" + key + " needs a value")
					}
					i++
					value = args[i]
				}
				if err := cli.Set(key, value); err != nil {
					message := err.Error()
					if key == "context-limit" {
						message = "invalid global launch option: " + message
					}
					return launch, nil, launchOverrideError(message)
				}
				launch.restartFlags = append(launch.restartFlags, args[start:i+1]...)
				continue
			case "r", "resume", "c", "continue":
				if launch.resume || len(command) > 0 {
					return launch, nil, unknownFlag(word, nil)
				}
				launch.resume = true
				launch.remembered = key == "c" || key == "continue"
				if launch.remembered && assigned {
					name, _, _ := strings.Cut(word, "=")
					return launch, nil, &usageError{name + " doesn't take a value"}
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
			if key == "print" || key == "p" {
				return launch, nil, &usageError{"use gx ask to run one request and exit"}
			}
			if cli.Lookup(key) == nil && key != "help" && key != "h" {
				return launch, nil, unknownFlag(word, append(registeredFlags(cli), "--version", "-v"))
			}
			start := len(flags)
			flags = append(flags, word)
			if f := cli.Lookup(key); f != nil && !assigned {
				b, ok := f.Value.(interface{ IsBoolFlag() bool })
				if !ok || !b.IsBoolFlag() {
					if i+1 == len(args) {
						return launch, nil, fmt.Errorf("flag needs an argument: %s", word)
					}
					i++
					flags = append(flags, args[i])
				}
			}
			if key != "instances" {
				launch.restartFlags = append(launch.restartFlags, flags[start:]...)
			}
			continue
		}
		// Only session resume continues through this parser after its verb.
		if len(command) != 0 {
			return launch, nil, &usageError{"usage: " + resumeUsage}
		}
		if launch.prompt == "" && !launch.resume && !literal {
			if word == "session" && i+1 < len(args) && args[i+1] == "resume" {
				command = []string{"session", "resume"}
				i++
				if i+1 < len(args) {
					next := args[i+1]
					switch next {
					case "--id":
						return launch, nil, &usageError{"session resume: --id was removed; use gx session resume <id>"}
					case "--resume":
						return launch, nil, &usageError{"session resume: --resume --last was removed; use gx session resume last"}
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
			case "replay", "pr", "issue", "hook", "hooks", "acp", "mod", "mods", "mcp", "models", "session", "sessions", "login", "logout", "help", "completion", "permissions", "config", "provider", "status", "doctor", "workspace", "credits", "balance", "teams", "usage", "slack", "upgrade", "update":
				command = args[i:]
			}
			if command != nil {
				break
			}
			if suggested := launchSuggestion(word); suggested != "" && suggested != word {
				return launch, nil, unknownName("command", word, suggested)
			}

		}
		if launch.prompt != "" {
			if launch.resume {
				return launch, nil, &usageError{"usage: " + resumeUsage}
			}
			return launch, nil, fmt.Errorf("quote the initial prompt as a single argument")
		}
		if strings.TrimSpace(word) == "" {
			return launch, nil, fmt.Errorf("initial prompt is empty")
		}
		launch.prompt = word
	}
	return launch, command, cli.Parse(flags)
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
