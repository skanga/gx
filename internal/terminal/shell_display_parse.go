package terminal

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// parseShellDisplay adapts shell syntax for the label parser only. Neither
// command execution nor approval uses the resulting tree.
func parseShellDisplay(command string) (*syntax.File, error) {
	parse := func(text string) (*syntax.File, error) {
		return syntax.NewParser().Parse(strings.NewReader(text), "")
	}
	f, err := parse(command)
	if err != nil && strings.Contains(command, "<\\\n<") {
		// A continued << is one redirect, including when the body contains
		// unmatched quotes. Leave other continuations and comments alone.
		command = strings.ReplaceAll(command, "<\\\n<", "<<")
		f, err = parse(command)
	}
	if e, ok := err.(syntax.ParseError); ok {
		// zsh glob qualifiers are ordinary word suffixes for display.
		pos := int(e.Pos.Offset())
		if pos > 0 && pos < len(command) && strings.HasPrefix(command[pos:], "(#") {
			if end := strings.IndexByte(command[pos:], ')'); end > 0 && !strings.ContainsAny(command[pos:pos+end], " \t\n;|&'") {
				command = command[:pos] + "'" + command[pos:pos+end+1] + "'" + command[pos+end+1:]
				f, err = parse(command)
			}
		}
	}
	if !strings.Contains(command, ")#") {
		return f, err
	}

	// mvdan/sh v3.8 can end the word before a # following a substitution
	// or extglob. Probe with a same-length literal to find those word parts
	// even when a mistaken comment swallowed a closing parenthesis.
	probe, probeErr := parse(strings.ReplaceAll(command, ")#", ")x"))
	if probeErr != nil {
		if err != nil {
			return f, err
		}
		probe = f
	}
	var fixed []byte
	syntax.Walk(probe, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp, *syntax.ExtGlob:
			end := int(n.End().Offset())
			if end > 0 && end < len(command) && command[end-1:end+1] == ")#" {
				if fixed == nil {
					fixed = []byte(command)
				}
				fixed[end] = 'x'
			}
		}
		return true
	})
	if fixed != nil {
		return parse(string(fixed))
	}
	return f, err
}
