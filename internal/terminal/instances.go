package terminal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/charmbracelet/x/term"
)

// Each instance runs its own terminal event loop. Only the foreground instance
// receives keyboard input and writes to the physical terminal.
type instanceHost struct {
	out           io.Writer
	file          *os.File
	raw           bool
	cooked        *term.State
	requests      chan instanceRequest
	exits         chan instanceExit
	stopped       chan struct{}
	workers       sync.WaitGroup
	rows          []*terminalInstance
	mu            sync.Mutex // serializes physical writes and changes of foreground
	active        *terminalInstance
	menu          bool
	selected      int
	number, total int // foreground position under mu
}

type terminalInstance struct {
	host   *instanceHost
	events chan inputEvent
	stop   chan struct{}
	redraw chan struct{}
}
type instanceRequest struct {
	from              *terminalInstance
	command, argument string
	reply             chan error
}
type instanceExit struct {
	from *terminalInstance
	err  error
}

func (i *terminalInstance) Write(p []byte) (int, error) {
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active != i || h.menu {
		return len(p), nil
	}
	return h.out.Write(p)
}

func (i *terminalInstance) command(command, argument string) error {
	r := instanceRequest{i, command, argument, make(chan error, 1)}
	select {
	case i.host.requests <- r:
	case <-i.host.stopped:
		return nil
	}
	select {
	case err := <-r.reply:
		return err
	case <-i.host.stopped:
		return nil
	}
}

// RunInstances shares a terminal between independent sessions. The factory opens
// each additional session with the requested agent profile.
func RunInstances(in *os.File, first *Terminal, resumed bool, count int, create func(string) (*Terminal, error)) (runErr error) {
	h := &instanceHost{out: first.Out, requests: make(chan instanceRequest), exits: make(chan instanceExit), stopped: make(chan struct{})}
	h.file, _ = first.Out.(*os.File)
	tty := h.file != nil && term.IsTerminal(in.Fd()) && term.IsTerminal(h.file.Fd())
	h.raw = runtime.GOOS != "windows" && tty
	if h.raw {
		state, err := term.MakeRaw(in.Fd())
		if err != nil {
			first.Agent.Session.Close()
			return err
		}
		h.cooked = state
		fmt.Fprint(h.out, "\x1b[?2004h\x1b[?5522h")
		defer func() {
			fmt.Fprint(h.out, "\x1b[?5522l\x1b[?2004l")
			runErr = errors.Join(runErr, term.Restore(in.Fd(), h.cooked))
		}()
	}
	defer func() {
		close(h.stopped)
		for _, row := range h.rows {
			close(row.stop)
		}
		h.workers.Wait()
	}()
	start := func(t *Terminal, resume, focus bool) {
		i := &terminalInstance{host: h, events: make(chan inputEvent), stop: make(chan struct{}), redraw: make(chan struct{}, 1)}
		h.rows = append(h.rows, i)
		if focus {
			h.mu.Lock()
			h.active = i
			h.mu.Unlock()
		}
		t.instance = i
		t.Out = i
		h.workers.Add(1)
		go func() {
			defer h.workers.Done()
			err := t.Run(in, resume)
			select {
			case h.exits <- instanceExit{i, err}:
			case <-h.stopped:
			}
		}()
	}
	start(first, resumed, true)
	for n := 1; n < count; n++ {
		t, err := create("")
		if err != nil {
			return err
		}
		start(t, false, false)
	}
	if count > 1 {
		h.focus(h.rows[0])
	}
	input := make(chan inputEvent)
	go readInput(in, h.raw, input, h.stopped)
	var pending inputEvent
	havePending := false
	for {
		var send chan inputEvent
		read := input
		if havePending {
			send = h.active.events
			read = nil
		}
		select {
		case ev := <-read:
			if h.menu && !ev.eof {
				h.menuInput(ev)
				continue
			}
			if len(h.rows) > 1 && ev.key == 24 && !ev.pasted {
				h.showMenu()
				continue
			}
			pending = ev
			havePending = true
		case send <- pending:
			havePending = false
		case exit := <-h.exits:
			if slices.Contains(h.rows, exit.from) || exit.err != nil {
				return exit.err
			}
		case req := <-h.requests:
			if req.from != h.active {
				req.reply <- errors.New("instance is no longer selected")
				continue
			}
			var err error
			switch req.command {
			case "/launch":
				var next *Terminal
				next, err = create(req.argument)
				if err == nil {
					start(next, false, false)
					h.focus(h.rows[len(h.rows)-1])
				}
			case "/close":
				if len(h.rows) == 1 {
					req.reply <- nil
					return nil
				}
				idx := slices.Index(h.rows, req.from)
				h.rows = slices.Delete(h.rows, idx, idx+1)
				h.focus(h.rows[max(0, idx-1)])
				close(req.from.stop)
			case "/agents":
				if len(h.rows) == 1 {
					err = errors.New("One gx instance is open. Use /launch to start another.")
				} else {
					h.showMenu()
				}
			}
			req.reply <- err
		}
	}
}

func (h *instanceHost) focus(i *terminalInstance) {
	h.mu.Lock()
	h.active = i
	h.number, h.total = slices.Index(h.rows, i)+1, len(h.rows)
	h.menu = false
	h.mu.Unlock()
	select {
	case i.redraw <- struct{}{}:
	default:
	}
}

func (h *instanceHost) showMenu() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.menu = true
	h.selected = slices.Index(h.rows, h.active)
	h.drawMenu()
}

func (h *instanceHost) drawMenu() {
	if h.raw {
		fmt.Fprint(h.out, "\x1b[H\x1b[2J")
	}
	fmt.Fprintf(h.out, "Agents %d\r\n", len(h.rows))
	for n := range h.rows {
		mark := " "
		if n == h.selected {
			mark = ">"
		}
		fmt.Fprintf(h.out, "%s gx %d\r\n", mark, n+1)
	}
	fmt.Fprint(h.out, "↑/↓ select · Enter switch · Esc cancel\r\n")
}
func (h *instanceHost) menuInput(ev inputEvent) {
	switch {
	case ev.key == 27 || ev.key == 24:
		h.focus(h.active)
	case ev.key == up:
		h.selected = (h.selected + len(h.rows) - 1) % len(h.rows)
		h.drawMenu()
	case ev.key == down:
		h.selected = (h.selected + 1) % len(h.rows)
		h.drawMenu()
	case ev.submit || ev.key == '\r' || ev.key == '\n':
		if s := strings.TrimSpace(ev.line); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > len(h.rows) {
				return
			}
			h.selected = n - 1
		}
		h.focus(h.rows[h.selected])
	}
}

func (i *terminalInstance) position() (int, int) {
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active != i {
		return 0, 0
	}
	return h.number, h.total
}
