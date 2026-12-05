// Package terminal coordinates input, cancellation and approvals on the user's terminal.
package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"

	"github.com/charmbracelet/x/term"

	"gx/internal/agent"
	"gx/internal/session"
)

const help = `/help                 Show commands and keys
/diff                 Review this session's edits
/resume [session-id]  Continue an earlier session
/mode [mode]          Show or change auto, ask, full-access
/quit                 Save and exit

Enter sends input. Ctrl-C interrupts a turn or clears an idle draft.
Up/Down recall history. Left/Right move the cursor. Home/End jump to either end.
On Unix, Ctrl-W erases a word and Ctrl-D exits at an empty prompt.
`

type question struct {
	ctx      context.Context
	text     string
	response chan bool
}
type Terminal struct {
	Agent         *agent.Agent
	Storage, Repo string
	Out           io.Writer
	mu            sync.Mutex
	questions     chan question
	raw           bool
	fd            uintptr
	frame         string
	tail          strings.Builder
	lineOpen      bool
}

func (t *Terminal) print(s string) {
	s = clean(s)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.raw {
		fmt.Fprint(t.Out, s)
		return
	}
	if t.frame != "" {
		// A draft is on screen. Keep streaming output above it and redraw the
		// draft once a line is complete, without interleaving model tokens.
		cut := strings.LastIndexByte(s, '\n') + 1
		if cut == 0 {
			t.tail.WriteString(s)
			return
		}
		t.tail.WriteString(s[:cut])
		line := t.tail.String()
		t.tail.Reset()
		t.tail.WriteString(s[cut:])
		s = line
		fmt.Fprint(t.Out, "\r\x1b[2K")
	}
	fmt.Fprint(t.Out, strings.ReplaceAll(s, "\n", "\r\n"), t.frame)
	if s != "" {
		t.lineOpen = !strings.HasSuffix(s, "\n")
	}
}

func (t *Terminal) draw(prefix string, c *composer) {
	if !t.raw {
		t.mu.Lock()
		defer t.mu.Unlock()
		fmt.Fprint(t.Out, prefix)
		return
	}
	width, _, err := term.GetSize(t.fd)
	if err != nil || width < 1 {
		width = 80
	}
	if len(prefix) >= width {
		prefix = ">"
	}
	draft, back := c.viewport(max(0, width-len(prefix)-1))
	frame := prefix + draft
	if back > 0 {
		frame += fmt.Sprintf("\x1b[%dD", back)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lineOpen {
		fmt.Fprint(t.Out, "\r\n")
		t.lineOpen = false
	}
	t.frame = frame
	fmt.Fprint(t.Out, "\r\x1b[2K", frame)
}

func (t *Terminal) hide() {
	if !t.raw {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.frame != "" {
		fmt.Fprint(t.Out, "\r\x1b[2K")
		t.frame = ""
	}
	if t.tail.Len() > 0 {
		fmt.Fprint(t.Out, t.tail.String(), "\r\n")
		t.tail.Reset()
	}
}

func (t *Terminal) confirm(ctx context.Context, text string) (bool, error) {
	q := question{ctx, text, make(chan bool, 1)}
	select {
	case t.questions <- q:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case answer := <-q.response:
		return answer, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (t *Terminal) transcript() {
	for _, m := range t.Agent.Session.Messages() {
		if m.Content != "" {
			t.print(m.Role + "> " + m.Content + "\n")
		}
	}
	for _, op := range t.Agent.Session.Operations() {
		if op.Status == "uncertain" {
			t.print("Unknown outcome: " + op.Call.Name + " " + op.Call.Arguments + "\n")
		}
	}
}

func (t *Terminal) resume(id string) error {
	ids, err := session.List(t.Storage, t.Repo)
	if err != nil {
		return err
	}
	if id == "" {
		for _, candidate := range ids {
			if candidate != t.Agent.Session.ID() {
				id = candidate
				break
			}
		}
	}
	if id == "" {
		return errors.New("no earlier session in this repository")
	}
	if id != t.Agent.Session.ID() {
		next, err := session.OpenID(t.Storage, t.Repo, id)
		if err != nil {
			return err
		}
		if err = t.Agent.Session.Close(); err != nil {
			next.Close()
			return err
		}
		t.Agent.Session = next
	} else if err := t.Agent.Session.Select(); err != nil {
		return err
	}
	t.print("Resumed " + id + "\n")
	t.transcript()
	return nil
}

func (t *Terminal) command(line string) bool {
	fields := strings.Fields(line)
	switch fields[0] {
	case "/quit", "/exit":
		return true
	case "/help":
		t.print(help)
	case "/diff":
		t.print(t.Agent.Session.Diff() + "\n")
	case "/resume":
		id := ""
		if len(fields) > 1 {
			id = fields[1]
		}
		if err := t.resume(id); err != nil {
			t.print(err.Error() + "\n")
		}
	case "/mode":
		if len(fields) > 1 {
			switch fields[1] {
			case "ask", "auto", "full-access":
				t.Agent.Mode = fields[1]
			default:
				t.print("Choose auto, ask or full-access.\n")
			}
		}
		t.print("Permission mode: " + t.Agent.Mode + "\n")
	default:
		t.print("Unknown command. Type /help.\n")
	}
	return false
}

func (t *Terminal) Run(in io.Reader, resumed bool) (runErr error) {
	t.questions = make(chan question)
	t.Agent.Print = t.print
	t.Agent.Confirm = t.confirm
	defer func() { runErr = errors.Join(runErr, t.Agent.Session.Close()) }()
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, watchedSignals...)
	defer signal.Stop(signals)
	inputFile, inputOK := in.(*os.File)
	outputFile, outputOK := t.Out.(*os.File)
	if runtime.GOOS != "windows" && inputOK && outputOK && term.IsTerminal(inputFile.Fd()) && term.IsTerminal(outputFile.Fd()) {
		state, err := term.MakeRaw(inputFile.Fd())
		if err != nil {
			return err
		}
		t.raw, t.fd = true, outputFile.Fd()
		fmt.Fprint(t.Out, "\x1b[?2004h")
		defer func() {
			fmt.Fprint(t.Out, "\x1b[?2004l")
			runErr = errors.Join(runErr, term.Restore(inputFile.Fd(), state))
		}()
	}
	stopInput := make(chan struct{})
	defer close(stopInput)
	events := make(chan inputEvent)
	go readInput(in, t.raw, events, stopInput)
	t.print("gx · " + t.Agent.Mode + " · /help for commands\n")
	if resumed {
		t.transcript()
	}
	var input composer
	loadHistory := func() {
		input = composer{}
		for _, m := range t.Agent.Session.Messages() {
			if m.Role == "user" {
				input.remember(m.Content)
			}
		}
	}
	loadHistory()
	prefix := "gx> "
	t.draw(prefix, &input)
	var done chan error
	var cancel context.CancelFunc
	var waiting *question
	var savedDraft composer
	defer func() {
		if cancel != nil {
			cancel()
			<-done
		}
		t.hide()
	}()
	interrupt := func() {
		t.hide()
		if waiting != nil {
			input = savedDraft
			prefix = "gx> "
			waiting = nil
		}
		if cancel != nil {
			cancel()
		} else {
			input.clear()
			t.print("^C\n")
			t.draw(prefix, &input)
		}
	}
	for {
		select {
		case s := <-signals:
			if resized(s) {
				if t.raw && (done == nil || waiting != nil || len(input.text) > 0) {
					t.draw(prefix, &input)
				}
			} else if s == os.Interrupt {
				interrupt()
			} else {
				return nil
			}
		case q := <-t.questions:
			if q.ctx.Err() != nil {
				continue
			}
			t.hide()
			savedDraft = input
			input = composer{}
			waiting = &q
			prefix = "Allow? [y/N] "
			t.print(q.text + "\n")
			t.draw(prefix, &input)
		case err := <-done:
			cancel()
			cancel = nil
			done = nil
			t.hide()
			if waiting != nil {
				input = savedDraft
				waiting = nil
			}
			if errors.Is(err, context.Canceled) {
				t.print("Interrupted.\n")
			} else if err != nil {
				t.print("Error: " + err.Error() + "\n")
			}
			prefix = "gx> "
			t.draw(prefix, &input)
		case ev := <-events:
			if ev.eof {
				return ev.err
			}
			line := ev.line
			if !ev.submit {
				switch ev.key {
				case 3:
					interrupt()
					continue
				case 4:
					if len(input.text) == 0 && done == nil {
						return nil
					}
				case '\n', '\r':
					ev.submit = true
					line = string(input.text)
				}
				if !ev.submit {
					input.edit(ev.key)
					t.draw(prefix, &input)
					continue
				}
			}
			if done != nil && waiting == nil {
				// The draft stays editable and can be sent after this turn.
				t.print("Turn in progress. Press Ctrl-C to interrupt.\n")
				continue
			}
			t.hide()
			if t.raw {
				t.print(prefix + line + "\n")
			}
			line = strings.TrimSpace(line)
			if waiting != nil {
				waiting.response <- strings.EqualFold(line, "y") || strings.EqualFold(line, "yes")
				waiting = nil
				input = savedDraft
				prefix = "gx> "
				if len(input.text) > 0 {
					t.draw(prefix, &input)
				}
				continue
			}
			input.remember(line)
			if strings.HasPrefix(line, "/") {
				priorID := t.Agent.Session.ID()
				if t.command(line) {
					return nil
				}
				if priorID != t.Agent.Session.ID() {
					loadHistory()
				}
				t.draw(prefix, &input)
				continue
			}
			if line == "" {
				t.draw(prefix, &input)
				continue
			}
			ctx, stop := context.WithCancel(context.Background())
			cancel = stop
			done = make(chan error, 1)
			go func(result chan error) { result <- t.Agent.Run(ctx, line) }(done)
		}
	}
}
