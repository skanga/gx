package terminal

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"unicode"

	"gx/internal/model"
	"gx/internal/workspace"
)

// ShellProgram identifies the executable and, for a shell script, its basename.
func ShellProgram(command string) string {
	// Show the program and omit shell arguments, which may contain credentials.
	words := strings.Fields(command)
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
		return program
	}
	return "shell"
}

func plainShellWord(word string) bool {
	return strings.IndexFunc(word, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/._-+", r)
	}) < 0
}

type shellStoryRow struct {
	index, calls int
	state        string
}

func (g *toolGroup) shellName(run workspace.ShellRun) string {
	if run.Action == "run" {
		return statusLine(ShellProgram(run.Command), 100)
	}
	if name := g.programs[run.SessionID]; name != "" {
		return name
	}
	return "shell session"
}

func (g *toolGroup) shellActivity(run workspace.ShellRun) string {
	name := g.shellName(run)
	switch run.Action {
	case "stop":
		return "Stopping " + name
	case "interact":
		if run.Chars != "" {
			return "Sending input to " + name
		}
		return "Waiting for " + name
	default:
		return "Running " + name
	}
}

func (g toolGroup) hasRunningJob() bool {
	for _, job := range g.jobs {
		if job.state == "running" {
			return true
		}
	}
	return false
}

func (g toolGroup) hasStoppedJob() bool {
	for _, job := range g.jobs {
		if job.state == "stopped" {
			return true
		}
	}
	return false
}

func (g *toolGroup) addShell(call model.Call, status, result string) {
	run, _ := workspace.ParseShellRun(call.Arguments)
	name := g.shellName(run)
	var outcome struct {
		State, Error, Output string
		SessionID            string `json:"session_id"`
		QuietNotice          string `json:"quiet_notice"`
		ExitCode             *int   `json:"exit_code"`
		Signal               int
	}
	parsed := json.Unmarshal([]byte(result), &outcome) == nil
	id := run.SessionID
	if run.Action == "run" {
		id = outcome.SessionID
		if id != "" {
			if g.programs == nil {
				g.programs = map[string]string{}
			}
			g.programs[id] = name
		}
	}
	// fx keeps a short, single foreground command when its words are plain.
	if id == "" && run.Action == "run" && len(run.Command) <= 60 && !strings.ContainsAny(run.Command, "\r\n") {
		words := strings.Fields(run.Command)
		short := len(words) > 0
		for _, word := range words {
			if !plainShellWord(word) {
				short = false
				break
			}
		}
		if short {
			name = strings.Join(words, " ")
		}
	}
	stopped := outcome.State == "stopped"
	failed := status != "completed" || outcome.Error != "" || !stopped && (outcome.Signal != 0 || outcome.ExitCode != nil && *outcome.ExitCode != 0)
	var row string
	switch {
	case failed:
		row = "Couldn't run " + name
		if outcome.ExitCode != nil {
			row = fmt.Sprintf("Exited %d %s", *outcome.ExitCode, name)
		} else if outcome.Signal != 0 {
			row = fmt.Sprintf("Signal %d %s", outcome.Signal, name)
		}
		detail := outcome.Error
		if detail == "" {
			detail = commandDiagnostic(outcome.Output)
		}
		if !parsed {
			detail = result
		}
		if detail != "" {
			row += " · " + statusLine(detail, 150)
		}
	case stopped:
		row = "Stopped " + name
	case outcome.State == "running":
		row = "Still running " + name
	default:
		row = "Ran " + name
	}
	g.failed = g.failed || failed
	g.ran = g.ran || !stopped && outcome.ExitCode != nil
	job, existing := g.jobs[id]
	count := g.count("shell")
	if !existing || id == "" {
		count.n++
		if count.n == 1 {
			count.first = name
		} else if count.first != name {
			count.different = true
		}
	}
	if id != "" && (parsed && status == "completed") {
		if g.jobs == nil {
			g.jobs = map[string]shellStoryRow{}
		}
		if !existing {
			job.index = len(g.rows)
			g.rows = append(g.rows, "")
		}
		job.calls++
		job.state = outcome.State
		if job.calls > 1 {
			row += fmt.Sprintf(" · %d calls", job.calls)
		}
		if outcome.QuietNotice != "" {
			row += "\n  " + statusLine(outcome.QuietNotice, 300)
		}
		g.rows[job.index] = row
		g.jobs[id] = job
		g.lastKey = ""
		return
	}
	// Ordinary successful invocations of the same script share a row.
	key := ""
	words := strings.Fields(run.Command)
	if !failed && len(words) >= 2 && (words[0] == "sh" || words[0] == "bash" || words[0] == "zsh") && plainShellWord(words[1]) && strings.HasSuffix(words[1], ".sh") {
		key = "shell " + words[0] + " " + words[1]
	}

	if key != "" && g.lastKey == key {
		g.repeats++
		g.rows[len(g.rows)-1] = fmt.Sprintf("Ran %s · %d calls", g.shellName(run), g.repeats)
	} else {
		g.rows = append(g.rows, row)
		g.repeats = 1
	}
	g.lastKey = key
}
