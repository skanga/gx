package terminal

import (
	"fmt"
	"maps"
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The parser is used exclusively for display. Never expand variables or run a
// substitution to find a name. Unknown syntax falls back to the launch program.
func shellSteps(command string) string {
	s := shellStepList{functions: map[string]bool{}, variables: map[string]string{}}
	s.parse(command, 0)
	if len(s.steps) == 0 {
		return ShellProgram(command)
	}
	label := strings.Join(s.steps, ", ")
	if s.count > len(s.steps) {
		label += fmt.Sprintf(" +%d more", s.count-len(s.steps))
	}
	return label
}

type shellStepList struct {
	all       bool
	programs  map[string]bool // optional diagnostic lookup, including steps omitted from the display
	steps     []string
	count     int
	last      string
	functions map[string]bool
	variables map[string]string
}

func (s *shellStepList) parse(command string, depth int) bool {
	f, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	if depth > 0 {
		// A child shell can read the containing scope without changing it.
		variables, functions := s.variables, s.functions
		s.variables, s.functions = maps.Clone(variables), maps.Clone(functions)
		defer func() { s.variables, s.functions = variables, functions }()
	}
	// Mark only the call on the receiving side of each pipe. The same
	// program used as a standalone command still deserves its own step.
	piped := map[syntax.Command]bool{}
	syntax.Walk(f, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Redirect:
			return false
		case *syntax.FuncDecl:
			s.functions[n.Name.Value] = true
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				piped[n.Y.Cmd] = true
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				for _, a := range n.Assigns {
					if a.Name != nil && a.Value != nil {
						s.variables[a.Name.Value] = a.Value.Lit()
					}
				}
				// A substitution in an assignment is itself work.
				return true
			}
			s.call(n.Args, piped[n], depth)
			return false
		}
		return true
	})
	return true
}

func shellLiteral(w *syntax.Word) string {
	if lit := w.Lit(); lit != "" {
		return lit
	}
	if len(w.Parts) == 1 {
		switch p := w.Parts[0].(type) {
		case *syntax.SglQuoted:
			return p.Value
		case *syntax.DblQuoted:
			return (&syntax.Word{Parts: p.Parts}).Lit()
		}
	}
	return ""
}

func shellSubcommand(word string) bool {
	if word == "" || word[0] < 'a' || word[0] > 'z' {
		return false
	}
	for _, ch := range word {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

func (s *shellStepList) call(words []*syntax.Word, piped bool, depth int) {
	var name string
	for len(words) > 0 {
		w := words[0]
		words = words[1:]
		program := shellLiteral(w)
		if program == "" {
			if len(w.Parts) == 0 {
				return
			}
			if p, ok := w.Parts[0].(*syntax.ParamExp); ok && len(w.Parts) == 1 && p.Exp == nil && p.Index == nil && p.Slice == nil && p.Repl == nil {
				program = s.variables[p.Param.Value]
			}
			if tail, ok := w.Parts[len(w.Parts)-1].(*syntax.Lit); ok && strings.HasPrefix(tail.Value, "/") {
				program = tail.Value
			}
		}
		if program == "" || !plainShellWord(program) {
			return
		}
		name = path.Base(program)
		switch name {
		case "env", "sudo", "nice", "timeout", "command", "exec", "builtin", "nohup":
			for len(words) > 0 {
				arg := shellLiteral(words[0])
				if arg == "" {
					return
				}
				if strings.HasPrefix(arg, "-") {
					words = words[1:]
					if len(words) > 0 && (arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir" || arg == "-n" && name == "nice") {
						words = words[1:]
					}
					continue
				}
				if strings.Contains(arg, "=") || name == "timeout" && arg[0] >= '0' && arg[0] <= '9' {
					words = words[1:]
					continue
				}
				break
			}
			name = ""
			continue
		}
		break
	}
	if name == "" || s.functions[name] {
		return
	}
	switch name {
	case "cd", "pushd", "popd", "export", "set", "unset", "source", ".", "true", ":", "exit", "wait", "trap", "shopt", "alias", "ulimit", "umask", "[", "[[", "test", "break", "continue", "return":
		return
	}
	if s.programs != nil {
		s.programs[name] = true
	}
	if piped {
		switch name {
		case "head", "tail", "grep", "rg", "egrep", "fgrep", "jq", "sed", "awk", "sort", "uniq", "wc", "cut", "tr", "tee", "less", "more", "cat", "column", "fold", "nl":
			return
		}
	}
	label := name
	switch name {
	case "sh", "bash", "dash", "ksh", "zsh":
		if depth < 2 && len(words) > 1 {
			flags := words[0].Lit()
			if strings.HasPrefix(flags, "-") && strings.Contains(flags, "c") {
				if script := shellLiteral(words[1]); script != "" && s.parse(script, depth+1) {
					return
				}
			}
		}
		fallthrough
	case "python", "python3", "ruby", "perl", "php", "node", "tsx":
		if len(words) > 0 {
			script := shellLiteral(words[0])
			if script != "" && !strings.HasPrefix(script, "-") && plainShellWord(script) {
				label += " " + path.Base(script)
			}
		}
	case "git", "gh", "make", "npm", "bun", "go", "cargo", "zig", "docker", "kubectl", "yarn", "pnpm":
		for name == "git" && len(words) > 1 && (words[0].Lit() == "-C" || words[0].Lit() == "-c") {
			words = words[2:]
		}
		for _, w := range words[:min(2, len(words))] {
			if !shellSubcommand(w.Lit()) {
				break
			}
			label += " " + w.Lit()
		}
	}
	if label != s.last {
		s.count++
		if s.all || len(s.steps) < 3 {
			s.steps = append(s.steps, label)
		}
		s.last = label
	}
}
