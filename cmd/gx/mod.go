package main

import (
	"fmt"
	"io"

	"gx/internal/profile"
)

const modUsage = "gx mod <enable|disable> NAME (aliases: on, off)"

func modCommand(storage string, args []string, out io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := fmt.Fprintln(out, modUsage)
		return err
	}
	if len(args) != 2 {
		return &usageError{modUsage}
	}
	var enabled bool
	switch args[0] {
	case "enable", "on":
		enabled = true
	case "disable", "off":
	default:
		return &usageError{modUsage}
	}
	if err := profile.SetModEnabled(storage, args[1], enabled); err != nil {
		return err
	}
	action := "Disabled"
	if enabled {
		action = "Enabled"
	}
	_, err := fmt.Fprintf(out, "%s %s.\n", action, args[1])
	return err
}
