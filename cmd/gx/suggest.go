package main

import (
	"flag"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type usageError struct{ message string }

func (e *usageError) Error() string { return e.message }

// fx compares up to 64 bytes and keeps the first closest name on a tie.
func nearestName(word string, names []string, limit int) string {
	if len(word) > 64 {
		return ""
	}
	best := ""
	for _, name := range names {
		if len(name) > 64 || len(name) > len(word)+limit || len(word) > len(name)+limit {
			continue
		}
		var row [65]int
		for i := 0; i <= len(name); i++ {
			row[i] = i
		}
		for i := 0; i < len(word); i++ {
			diagonal := row[0]
			row[0] = i + 1
			for j := 1; j <= len(name); j++ {
				old := row[j]
				cost := diagonal
				if word[i] != name[j-1] {
					cost++
				}
				row[j] = min(old+1, row[j-1]+1, cost)
				diagonal = old
			}
		}
		if cost := row[len(name)]; cost <= limit {
			best = name
			if cost == 0 {
				break
			}
			limit = cost - 1
		}
	}
	return best
}

func unknownName(kind, word, suggestion string) error {
	if strings.IndexFunc(word, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		word = strconv.QuoteToASCII(word)
	}
	msg := fmt.Sprintf("unknown %s %s", kind, word)
	if suggestion != "" {
		msg += " (did you mean " + suggestion + "?)"
	}
	return &usageError{msg}
}

func launchSuggestion(word string) string {
	switch word {
	case "version", "continue":
		return "--" + word
	}
	limit := 2
	if len(word) <= 4 {
		limit = 1
	}
	return nearestName(word, strings.Fields(completionCommands[""]), limit)
}

func unknownFlag(word string, flags []string) error {
	name, _, _ := strings.Cut(word, "=")
	return unknownName("flag", name, nearestName(name, flags, 2))
}

func registeredFlags(cli *flag.FlagSet) []string {
	names := []string{"--help", "-h"}
	cli.VisitAll(func(f *flag.Flag) {
		prefix := "--"
		if len(f.Name) == 1 {
			prefix = "-"
		}
		names = append(names, prefix+f.Name)
	})
	return names
}

// Let flag.Parse handle values, help and operands. Diagnose unrecognized flags
// before flag.Parse prints its generic usage message.
func parseFlags(cli *flag.FlagSet, args []string) error {
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "-" || word == "--" || !strings.HasPrefix(word, "-") {
			break
		}
		key, _, attached := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(word, "-"), "-"), "=")
		f := cli.Lookup(key)
		if f == nil {
			if key == "h" || key == "help" {
				break
			}
			return unknownFlag(word, registeredFlags(cli))
		}
		b, ok := f.Value.(interface{ IsBoolFlag() bool })
		if !attached && (!ok || !b.IsBoolFlag()) {
			i++
		}
	}
	return cli.Parse(args)
}
