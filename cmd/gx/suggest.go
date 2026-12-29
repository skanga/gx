package main

import (
	"flag"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"gx/internal/cliarg"
)

type usageError struct{ message string }

func (e *usageError) Error() string { return e.message }

func nearestName(word string, names []string, limit int) string {
	return cliarg.NearestName(word, names, limit)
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
	return nearestName(word, append(strings.Fields(completionCommands[""]), "replay"), limit)
}

func unknownFlag(word string, flags []string) error {
	name := word
	if strings.HasPrefix(word, "--") {
		name, _, _ = strings.Cut(word, "=")
	}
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
