package main

import (
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode"

	"gx/internal/terminal"

	"github.com/charmbracelet/x/term"
)

// An open tool row stays visible while the tool runs. Finish it before writing
// assistant text or an approval prompt, so both can use native scrollback.
type askTerminal struct {
	out      io.Writer
	label    string
	count    int
	partial  bool
	markdown *terminal.MarkdownStream
}

func (t *askTerminal) header(model, effort string, fast, color bool) {
	theme := os.Getenv("GX_THEME")
	t.markdown = terminal.NewMarkdownStream(t.out, color, theme == "light" || theme == "fx-light", func() int {
		if file, ok := t.out.(*os.File); ok {
			w, _, _ := term.GetSize(file.Fd())
			return w
		}
		return 0
	})
	name := "gx"
	if color {
		name = "\x1b[1mgx\x1b[0m"
	}
	fmt.Fprintf(t.out, "%s %s", name, buildVersion())
	if model != "" {
		fmt.Fprint(t.out, " · ", printableSetting(model))
		if effort != "" {
			fmt.Fprint(t.out, " · ", printableSetting(effort))
		}
		if fast {
			fmt.Fprint(t.out, " · fast")
		}
	}
	fmt.Fprint(t.out, " · gx ask --help\n\n")
}

func (t *askTerminal) finishLine() {
	t.markdown.Finish()
	if t.count > 1 {
		fmt.Fprintf(t.out, " · %d calls", t.count)
	}
	if t.count > 0 || t.partial {
		fmt.Fprintln(t.out)
	}
	t.label, t.count, t.partial = "", 0, false
}

func (t *askTerminal) text(text string) {
	if text == "" {
		return
	}
	if t.count > 0 {
		t.finishLine()
	}
	t.markdown.Push(text)
}

func (t *askTerminal) tool(label, status string) {
	if status == "started" {
		if t.count > 0 && t.label == label {
			t.count++
			return
		}
		t.finishLine()
		fmt.Fprint(t.out, "● ", label)
		t.label, t.count = label, 1
		return
	}
	if status == "completed" {
		return
	}
	if t.count == 0 {
		fmt.Fprint(t.out, "● ", label)
		t.partial = true
	}
	fmt.Fprint(t.out, " · ", printableSetting(status))
	t.finishLine()
}

func askToolLabel(name, target string) string {
	switch name {
	case "read_file":
		return strings.TrimSpace("Reading " + printableSetting(target))
	case "edit_file":
		return strings.TrimSpace("Editing " + printableSetting(target))
	case "write_file":
		return strings.TrimSpace("Writing " + printableSetting(target))
	case "list_files", "glob_files":
		return strings.TrimSpace("Listing files " + printableSetting(target))
	case "search", "grep_files":
		return strings.TrimSpace("Searching " + printableSetting(target))
	case "shell":
		// Show the program and omit shell arguments, which may contain credentials.
		words := strings.Fields(target)
		for i, word := range words {
			if key, value, ok := strings.Cut(word, "="); ok {
				if key == "" || !plainShellWord(key) || !plainShellWord(value) {
					break
				}
				continue
			}
			if !plainShellWord(word) {
				break
			}
			program := path.Base(word)
			if (program == "sh" || program == "bash") && i+1 < len(words) {
				script := words[i+1]
				if !strings.HasPrefix(script, "-") && strings.HasSuffix(script, ".sh") && plainShellWord(script) {
					program += " " + path.Base(script)
				}
			}
			return "Running " + program
		}
		return "Running shell"
	default:
		return "Using " + printableSetting(name)
	}
}

func plainShellWord(word string) bool {
	return strings.IndexFunc(word, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/._-+", r)
	}) < 0
}
