package main

import (
	"flag"
	"fmt"
	"strings"
)

type launchOptions struct {
	prompt     string
	resumeID   string
	resume     bool
	remembered bool
	pick       bool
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
			key, value, assigned := strings.Cut(strings.TrimLeft(word, "-"), "=")
			if err := directoryFlagError(key, value, assigned, args[i+1:]); err != nil {
				return launch, nil, err
			}
			switch key {
			case "r", "resume", "c", "continue":
				launch.resume = true
				launch.pick = false
				launch.remembered = key == "c" || key == "continue"
				launch.resumeID = ""
				if assigned {
					if key == "c" || key == "continue" || value == "" {
						return launch, nil, fmt.Errorf("invalid resume target in %q", word)
					}
					launch.resumeID = value
				} else if (key == "r" || key == "resume") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
					i++
					launch.resumeID = args[i]
				} else if word == "-r" || word == "--resume" {
					launch.pick = true
				}
				continue
			}
			if key == "print" || key == "p" {
				return launch, nil, &usageError{"use gx ask to run one request and exit"}
			}
			if cli.Lookup(key) == nil && key != "help" && key != "h" {
				return launch, nil, unknownFlag(word, append(registeredFlags(cli), "--version", "-v"))
			}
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
			continue
		}
		if len(command) >= 2 && command[0] == "session" && command[1] == "resume" {
			command = append(command, word)
			continue
		}
		if launch.prompt == "" && !launch.resume && !literal {
			if word == "session" && i+1 < len(args) && args[i+1] == "resume" {
				command = []string{"session", "resume"}
				i++
				continue
			}
			switch word {
			case "mod", "mods", "mcp", "models", "session", "sessions", "login", "logout", "help", "completion", "permissions", "config", "provider", "status", "doctor", "workspace":
				command = args[i:]
			case "pr", "issue", "teams", "credits", "balance", "usage", "hook", "slack", "upgrade", "update", "acp":
				return launch, nil, fmt.Errorf("gx command %q is not implemented", word)
			}
			if command != nil {
				break
			}
			if suggested := launchSuggestion(word); suggested != "" && suggested != word {
				return launch, nil, unknownName("command", word, suggested)
			}

		}
		if launch.prompt != "" {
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
