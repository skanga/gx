package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gx/internal/filelock"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/syntax"

	"github.com/charmbracelet/x/term"
)

// Each instance runs its own terminal event loop. Only the foreground instance
// receives keyboard input and writes to the physical terminal.
type instanceHost struct {
	storage          string
	group            profile.HostGroup
	changed          chan struct{}
	relaunching      atomic.Bool
	restartWaiting   atomic.Pointer[chan struct{}]
	restartRequested chan struct{} // protected by mu
	awaitingPicker   bool
	recordError      string
	out              io.Writer
	file             *os.File
	tape             *terminalTape
	raw              bool
	cooked           *term.State
	requests         chan instanceRequest
	exits            chan instanceExit
	stopped          chan struct{}
	workers          sync.WaitGroup
	rows             []*terminalInstance
	mu               sync.Mutex // serializes physical writes and changes of foreground
	active           *terminalInstance
	menu             bool
	selected         string
	selectCurrent    bool
	previewRoot      *terminalInstance // protected by mu while the picker is open
	armed            string
	closeError       string
	closePrevious    string
	closing          <-chan instanceCloseResult
	editKey          key
	roster           []instanceMenuRow
	shown            instanceMenuRow
	snapshots        chan instanceSnapshot
	lastFrame        string
	search           composer
	previewID        string
	preview          transcriptPager
	generation       os.FileInfo
	number, total    int // foreground position under mu
}

type terminalInstance struct {
	removed       atomic.Bool
	dismissPicker atomic.Bool
	rendered      *renderCounters
	heldForUpdate sync.Map // session ID to the restart request which paused it
	host          *instanceHost
	root          atomic.Pointer[session.Session]
	notice        chan struct{}
	activity      instanceActivity // protected by host.mu
	finished      bool
	closeRequests chan instanceCloseRequest
	refresh       chan struct{}
	idleProbe     chan chan bool
	update        chan string
	snapshot      instanceSnapshot
	events        chan inputEvent
	stop          chan struct{}
	redraw        chan struct{}
}

// The terminal event loop snapshots its roster so the host never reads a
// changing model, session selection, or child view from another goroutine.
type instanceSnapshot struct {
	owner   *terminalInstance
	root    *session.Session
	rows    []agentListRow
	current string
	palette syntax.Palette
}

type instanceCloseRequest struct {
	child session.LiveAgent
	reply chan instanceCloseResult
}
type instanceCloseResult struct {
	snapshot instanceSnapshot
	err      error
}

type instanceMenuRow struct {
	agentListRow
	owner *terminalInstance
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
	n, shown, err := i.writeForeground(p, nil)
	if !shown {
		return len(p), nil
	}
	return n, err
}

// A pending main-screen reset must survive a write suppressed by the picker
// or a foreground change. Ordinary background output remains in its transcript.
func (i *terminalInstance) writeForeground(p []byte, beforeWrite func(*os.File)) (int, bool, error) {
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active != i || h.menu {
		return 0, false, nil
	}
	if beforeWrite != nil && h.file != nil {
		beforeWrite(h.file)
	}
	n, err := (renderWriter{h.out, i.rendered}).Write(p)
	return n, true, err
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

// RelaunchRequest is returned to the CLI after terminal restoration and session cleanup.
type RelaunchRequest struct {
	Members    []profile.HostMember
	Selected   int
	Continuing []string
}

// saveRelaunch runs after every instance acknowledged a safe restart boundary.
func (h *instanceHost) saveRelaunch(request *RelaunchRequest) {
	request.Selected = slices.Index(h.rows, h.active)
	for _, row := range h.rows {
		root := row.root.Load()
		id := root.SavedID()
		// Parents waiting for paused children have no checkpoint of their own.
		if id != "" && (row.Paused(root.ID()) || root.HasPendingForegroundWork()) {
			request.Continuing = append(request.Continuing, id)
		}
		request.Members = append(request.Members, profile.HostMember{ID: id, Profile: root.AgentProfile().Name})
	}
}

func (i *terminalInstance) Paused(id string) bool {
	wait, ok := i.heldForUpdate.Load(id)
	return ok && i.host.restartWaiting.Load() == wait
}

func (i *terminalInstance) Requested() <-chan struct{} {
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.restartRequested == nil {
		h.restartRequested = make(chan struct{})
		if i.Pending() {
			close(h.restartRequested)
		}
	}
	return h.restartRequested
}

func (i *terminalInstance) Pending() bool { return i.host.restartWaiting.Load() != nil }

// Pause holds a checkpoint until relaunch, cancellation, or a child approval.
func (i *terminalInstance) Pause(ctx context.Context, id string, approval <-chan struct{}, save func() error) error {
	wait := i.host.restartWaiting.Load()
	if wait == nil {
		return nil
	}
	if err := save(); err != nil {
		return err
	}
	i.heldForUpdate.Store(id, wait)
	defer i.heldForUpdate.Delete(id)
	select {
	case <-*wait:
		return nil
	case <-approval:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Startup is best effort once the requested session and its group are open.
func fillInstances(out io.Writer, opened, requested int, launch func() error) {
	for ; opened < requested; opened++ {
		if err := launch(); err != nil {
			fmt.Fprintf(out, "Started %d of %d gx instances: %v\r\n", opened, requested, err)
			return
		}
	}
}

// RunInstances shares a terminal between independent sessions. The factory opens
// each additional session with the requested agent profile.
func RunInstances(in *os.File, first *Terminal, resumed bool, count int, restored *RelaunchRequest, create func(name, resumeID string) (*Terminal, error)) (runErr error) {
	h := &instanceHost{storage: first.Storage, awaitingPicker: first.PickSession, changed: make(chan struct{}, 1), out: first.Out, requests: make(chan instanceRequest), exits: make(chan instanceExit), snapshots: make(chan instanceSnapshot), stopped: make(chan struct{})}
	h.file, _ = first.Out.(*os.File)
	tty := h.file != nil && term.IsTerminal(in.Fd()) && term.IsTerminal(h.file.Fd())
	h.raw = runtime.GOOS != "windows" && tty
	if h.raw {
		tape, err := openTerminalTape(h.file, first.Storage, first.Version)
		if err != nil {
			first.Agent.Session.Close()
			return err
		}
		if tape != nil {
			h.tape, h.out = tape, tape
			defer tape.close()
		}
		state, err := term.MakeRaw(in.Fd())
		if err != nil {
			first.Agent.Session.Close()
			return err
		}
		h.cooked = state
		fmt.Fprint(h.out, enableInputModes(true))
		defer func() {
			fmt.Fprint(h.out, disableInputModes())
			runErr = errors.Join(runErr, term.Restore(in.Fd(), h.cooked))
		}()
	}
	defer func() {
		close(h.stopped)
		for _, row := range h.rows {
			close(row.stop)
		}
		h.workers.Wait()
		if restored == nil || runErr == nil {
			h.syncGroup()
		}
		if runErr == nil && h.active != nil && (first.Relaunch == nil || len(first.Relaunch.Members) == 0) {
			id := h.active.root.Load().SavedID()
			for _, row := range h.rows {
				if id != "" {
					break
				}
				id = row.root.Load().SavedID()
			}
			if id != "" {
				newline := "\n"
				if h.raw {
					newline = "\r\n"
				}
				fmt.Fprintf(h.out, "Resume this session with:%sgx --resume %s%s", newline, id, newline)
			}
		}
	}()
	updates := first.Updates
	latestUpdate := ""
	start := func(t *Terminal, resume, focus bool) {
		t.upgradeRelaunch = restored != nil
		t.Relaunch = first.Relaunch
		t.updateLabel = latestUpdate
		i := &terminalInstance{host: h, rendered: &t.counters, idleProbe: make(chan chan bool, 1), update: make(chan string, 1), notice: make(chan struct{}, 1), closeRequests: make(chan instanceCloseRequest, 1), refresh: make(chan struct{}, 1), events: make(chan inputEvent), stop: make(chan struct{}), redraw: make(chan struct{}, 1)}
		if restored != nil && slices.Contains(restored.Continuing, t.Agent.Session.ID()) {
			t.continueUpdate = true
		}
		if t.Relaunch != nil {
			t.Agent.UpdateRestart = i
		}
		i.root.Store(t.Agent.Session)
		id := t.Agent.Session.ID()
		i.snapshot = instanceSnapshot{i, t.Agent.Session, []agentListRow{{agent: session.LiveAgent{ID: id}, cells: [5]string{"", "new session", "idle", t.Model}}}, id, syntax.Palette{}}
		h.mu.Lock()
		h.rows = append(h.rows, i)
		if focus {
			h.active = i
		}
		h.mu.Unlock()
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
	first.checkInterrupted = !resumed && !first.PickSession && restored == nil && first.ProgramResume == nil
	start(first, resumed, true)
	startup := func(resumeID string) error {
		var others []profile.HostMember
		if restored != nil && resumeID == "" {
			for _, member := range restored.Members {
				if member.ID != "" {
					resumeID = member.ID
					break
				}
			}
		}
		if resumeID != "" {
			group, siblings, err := profile.RestoreHostGroup(h.storage, resumeID)
			others = siblings
			if err != nil {
				fmt.Fprintf(first.instance, "Could not read session groups: %v\r\n", err)
			}
			h.group = group
		}
		if restored != nil {
			others = restored.Members[1:]
		}
		for _, other := range others {
			name := other.Profile
			if restored != nil && other.ID != "" {
				// The saved session carries its live model and profile settings.
				name = ""
			}
			t, err := create(name, other.ID)
			if err != nil {
				if restored != nil {
					return err
				}
				if errors.Is(err, filelock.ErrBusy) {
					// Another live host owns this sibling and may still update its record.
					h.group = profile.HostGroup{}
					err = errors.New("another gx is using that session; close it there and try again")
				}
				if !errors.Is(err, os.ErrNotExist) {
					fmt.Fprintf(first.instance, "Couldn't bring back session %s with this one: %v\r\n", other.ID, err)
				}
				continue
			}
			start(t, other.ID != "", false)
		}
		fillInstances(first.instance, len(h.rows), count, func() error {
			t, err := create("", "")
			if err != nil {
				return err
			}
			start(t, false, false)
			return nil
		})
		if len(h.rows) > 1 {
			selected := 0
			if restored != nil {
				selected = restored.Selected
			}
			h.focus(h.rows[selected])
		}
		h.syncGroup()
		return nil
	}
	if !h.awaitingPicker {
		var id string
		if resumed {
			id = h.rows[0].root.Load().ID()
		}
		if err := startup(id); err != nil {
			return err
		}
	}
	var refresh *time.Ticker
	defer func() {
		if refresh != nil {
			refresh.Stop()
		}
	}()
	input := make(chan inputEvent)
	go readTerminalInput(in, h.raw, input, h.stopped, h.tape)
	var pending inputEvent
	havePending := false
	var restartTimer *time.Timer
	var restartTick <-chan time.Time
	var replies chan bool
	outstanding := 0
	cancelled := false
	defer func() {
		if restartTimer != nil {
			restartTimer.Stop()
		}
	}()
	schedule := func(delay time.Duration) {
		replies = nil
		if !h.raw || first.Relaunch == nil || latestUpdate == "" || cancelled {
			return
		}
		if restartTimer == nil {
			restartTimer = time.NewTimer(delay)
		} else {
			restartTimer.Reset(delay)
		}
		restartTick = restartTimer.C
	}
	notifyUpdate := func() {
		for _, row := range h.rows {
			select {
			case <-row.update:
			default:
			}
			row.update <- latestUpdate
		}
	}
	for {
		var tick <-chan time.Time
		if h.menu {
			if refresh == nil {
				refresh = time.NewTicker(400 * time.Millisecond)
			}
			tick = refresh.C
		} else if refresh != nil {
			refresh.Stop()
			refresh = nil
		}
		var send chan inputEvent
		read := input
		if h.closing != nil {
			// Keep keystrokes in order until the owner returns the updated tree.
			read = nil
		}
		if havePending {
			send = h.active.events
			read = nil
		}
		select {
		case label, ok := <-updates:
			if !ok {
				updates = nil
				continue
			}
			latestUpdate = label
			cancelled = false
			notifyUpdate()
			schedule(2 * time.Second)
		case <-restartTick:
			restartTick = nil
			if havePending || h.menu || h.closing != nil || h.awaitingPicker {
				schedule(2 * time.Second)
				continue
			}
			// Each event loop checks its own mutable state. Buffered replies
			// let a keyboard event invalidate the probe without blocking a worker.
			replies = make(chan bool, len(h.rows))
			outstanding = len(h.rows)
			for _, row := range h.rows {
				select {
				case <-row.idleProbe:
				default:
				}
				row.idleProbe <- replies
			}
		case idle := <-replies:
			if !idle {
				schedule(2 * time.Second)
				continue
			}
			outstanding--
			if outstanding == 0 {
				h.relaunching.Store(true)
				h.saveRelaunch(first.Relaunch)
				return nil
			}
		case result := <-h.closing:
			h.closing = nil
			result.snapshot.owner.snapshot = result.snapshot
			if result.err != nil {
				h.closeError = clean(result.err.Error())
			} else {
				h.selected = h.closePrevious
			}
			h.drawMenu()
		case <-h.changed:
			h.syncGroup()
		case <-tick:
			h.refreshMenu()
		case snapshot := <-h.snapshots:
			snapshot.owner.snapshot = snapshot
			if h.menu {
				if h.selectCurrent && snapshot.owner == h.active {
					h.selected = snapshot.current
					h.selectCurrent = false
				}
				h.drawMenu()
			}
		case ev := <-read:
			if latestUpdate != "" && first.Relaunch != nil && h.raw && (ev.key != 0 || ev.chord != "" || ev.pasted || ev.submit) {
				if !h.menu && !ev.pasted && (ev.key == 7 || ev.chord == "ctrl+g") {
					h.mu.Lock()
					wait := h.restartWaiting.Swap(nil)
					cancelled = wait != nil
					if cancelled {
						close(*wait)
						h.restartRequested = nil
					} else {
						waitCh := make(chan struct{})
						h.restartWaiting.Store(&waitCh)
						if h.restartRequested != nil {
							close(h.restartRequested)
						}
					}
					h.mu.Unlock()
					if cancelled {
						restartTick = nil
					}
					notifyUpdate()
					schedule(0)
					continue
				}
				schedule(2 * time.Second)
			}
			if h.menu && !ev.eof {
				if id := h.menuInput(ev); id != "" {
					pending = inputEvent{agentID: id}
					if ev.pasted {
						pending = ev
						pending.agentID = id
					}
					havePending = true
				}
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
			schedule(2 * time.Second)
			if req.from != h.active {
				req.reply <- errors.New("instance is no longer selected")
				continue
			}
			var err error
			switch req.command {
			case "startup":
				if h.awaitingPicker {
					h.awaitingPicker = false
					err = startup(req.argument)
				}
			case "/launch":
				var next *Terminal
				next, err = create(req.argument, "")
				if err == nil {
					start(next, false, false)
					h.focus(h.rows[len(h.rows)-1])
				}
			case "/close":
				if len(h.rows) == 1 {
					req.reply <- nil
					return nil
				}
				next := h.remove(req.from)
				h.focus(next)
			case "/agents":
				h.showMenu()
			}
			req.reply <- err
		}
	}
}

func (i *terminalInstance) sessionChanged(s *session.Session) {
	i.root.Store(s)
	select {
	case i.host.changed <- struct{}{}:
	default:
	}
}

func (h *instanceHost) syncGroup() {
	if h.awaitingPicker {
		return
	}
	var members []profile.HostMember
	for _, row := range h.rows {
		s := row.root.Load()
		if id := s.SavedID(); id != "" {
			members = append(members, profile.HostMember{ID: id, Profile: s.AgentProfile().Name})
		}
	}
	if err := h.group.Save(h.storage, members); err != nil {
		if h.recordError != err.Error() && h.active != nil {
			fmt.Fprintf(h.active, "Could not save session group: %v\r\n", err)
			h.recordError = err.Error()
		}
	} else {
		h.recordError = ""
	}
}

// remove closes one of two or more roots and returns its surviving neighbor.
func (h *instanceHost) remove(row *terminalInstance) *terminalInstance {
	h.mu.Lock()
	idx := slices.Index(h.rows, row)
	h.rows = slices.Delete(h.rows, idx, idx+1)
	next := h.rows[max(0, idx-1)]
	if h.active == row {
		h.active = next
	}
	h.number, h.total = slices.Index(h.rows, h.active)+1, len(h.rows)
	h.mu.Unlock()
	row.removed.Store(true)
	close(row.stop)
	h.syncGroup()
	return next
}

func (h *instanceHost) focus(i *terminalInstance) {
	h.mu.Lock()
	h.active = i
	if !i.activity.childOnScreen {
		i.finished = false
	}
	h.previewRoot = nil
	h.number, h.total = slices.Index(h.rows, i)+1, len(h.rows)
	h.menu = false
	h.mu.Unlock()
	select {
	case i.redraw <- struct{}{}:
	default:
	}
}

func (h *instanceHost) showMenu() {
	// Ctrl+X is consumed by the host. Signal the foreground loop before
	// requesting its roster, even if focus returns to the same instance.
	h.active.dismissPicker.Store(true)
	h.mu.Lock()
	h.menu = true
	h.mu.Unlock()
	h.armed, h.editKey, h.closeError = "", 0, ""
	h.selectCurrent = true
	h.selected = h.active.snapshot.current
	h.lastFrame, h.previewID = "", ""
	h.search = composer{}
	h.refreshMenu()
	h.drawMenu()
}

func (h *instanceHost) refreshMenu() {
	for _, i := range h.rows {
		select {
		case i.refresh <- struct{}{}:
		default:
		}
	}
}

func (row instanceMenuRow) closeKind(instances int) string {
	if row.agent.ID != row.owner.snapshot.root.ID() {
		return "subagent"
	}
	if instances > 1 {
		return "instance"
	}
	return ""
}

func (h *instanceHost) drawMenu() {
	h.roster = h.roster[:0]
	h.shown = instanceMenuRow{}
	var rows []agentListRow
	query := foldAgentSearch(string(h.search.text))
	for n, owner := range h.rows {
		for idx, row := range owner.snapshot.rows {
			if !h.raw && idx > 0 {
				continue
			}
			if idx == 0 {
				h.mu.Lock()
				if owner.activity.rootWait != "" {
					row.cells[2] = owner.activity.rootWait
				} else if owner.finished && row.cells[2] == "idle" {
					row.cells[2] = "finished"
				}
				h.mu.Unlock()
				row.cells[0] = "main"
				if len(h.rows) > 1 {
					row.cells[0] = fmt.Sprintf("gx %d", n+1)
				}
			}
			// The transcript remains on screen when the last match disappears.
			if row.agent.ID == h.selected {
				h.shown = instanceMenuRow{row, owner}
			}
			if query != "" && !strings.Contains(foldAgentSearch(row.cells[0]+" "+row.cells[1]), query) {
				continue
			}
			h.roster = append(h.roster, instanceMenuRow{row, owner})
			rows = append(rows, row)
		}
	}
	selected := slices.IndexFunc(h.roster, func(r instanceMenuRow) bool { return r.agent.ID == h.selected })
	if selected < 0 && len(rows) > 0 {
		selected = 0
		h.selected = h.roster[0].agent.ID
		h.shown = h.roster[0]
	}
	w, hgt := 80, 24
	if h.raw {
		if width, height, err := term.GetSize(h.file.Fd()); err == nil && width > 0 && height > 0 {
			w, hgt = width, height
		}
	}
	var lines []string
	limit := min(len(rows), max(1, hgt-5))
	start := max(0, min(selected-limit/2, len(rows)-limit))
	if h.raw {
		h.mu.Lock()
		h.previewRoot = nil
		if h.shown.owner != nil {
			row := h.shown
			if row.agent.ID == row.owner.snapshot.root.ID() {
				h.previewRoot = row.owner
				row.owner.finished = false
			}
		}
		h.mu.Unlock()
	}
	if h.raw && h.shown.owner != nil {
		lines = h.previewRows(h.shown, w, max(1, hgt-limit-4))
	}
	lines = append(lines, fmt.Sprintf("Agents %d", len(rows)))
	if h.raw {
		lines = append(lines, "Search: "+clean(string(h.search.text)))
	}
	cols := agentColumnWidths(rows, w)
	for idx, row := range rows[start : start+limit] {
		lines = append(lines, row.line(cols, idx+start == selected))
	}
	if h.raw && h.active != nil {
		paintAgentRows(lines[len(lines)-limit:], rows[start:start+limit], selected-start, h.active.snapshot.palette)
	}
	hint := "↑/↓ preview · Enter switch · Esc back"
	if len(h.search.text) > 0 {
		hint = "↑/↓ preview · Enter switch · Esc clear"
	} else if selected >= 0 && h.roster[selected].closeKind(len(h.rows)) != "" {
		hint = "↑/↓ preview · Enter switch · Delete close · Esc back"
		if h.armed == h.selected {
			hint = "Press Delete again to close this " + h.roster[selected].closeKind(len(h.rows))
		}
	}
	if h.closeError != "" {
		hint = h.closeError
	}
	lines = append(lines, hint)
	frame := strings.Join(lines, "\r\n") + "\r\n"
	if h.raw {
		frame = "\x1b[H\x1b[2J" + frame
	}
	if frame != h.lastFrame {
		fmt.Fprint(h.out, frame)
		h.lastFrame = frame
	}
}

func (h *instanceHost) previewRows(row instanceMenuRow, width, height int) []string {
	if row.agent.ID != h.previewID || h.preview.width != width {
		h.previewID = row.agent.ID
		h.preview = transcriptPager{width: width, follow: true}
		h.generation = nil
	}
	var messages []model.Message
	var ops []session.Operation
	changed := false
	if root := row.owner.snapshot.root; row.agent.ID == root.ID() {
		revision, m, o := root.TranscriptSince(h.preview.revision)
		changed = revision != h.preview.revision
		h.preview.revision, messages, ops = revision, m, o
	} else {
		info, m, o, err := row.agent.Transcript(h.generation)
		if err != nil {
			return []string{"Transcript unavailable"}
		}
		changed = info != h.generation
		h.generation, messages, ops = info, m, o
	}
	if changed {
		h.preview.entries = transcriptEntries(messages, ops)
		h.preview.cache = make(map[int][]string)
	}
	return h.preview.viewport(0, height)
}

func (h *instanceHost) menuInput(ev inputEvent) string {
	ev.key = ev.pickerKey()
	h.selectCurrent = false
	h.closeError = ""
	idx := slices.IndexFunc(h.roster, func(r instanceMenuRow) bool { return r.agent.ID == h.selected })
	k := ev.key
	if k == 8 {
		k = 127
	}
	if k != h.editKey {
		h.editKey = 0
	}
	if k != del && k != 127 {
		h.armed = ""
	}
	switch {
	case k == del || k == 127:
		if len(h.search.text) > 0 || h.editKey == k {
			h.editKey = k
			h.armed = ""
			h.search.edit(k)
		} else if idx >= 0 {
			row := h.roster[idx]
			switch kind := row.closeKind(len(h.rows)); {
			case kind == "":
			case h.armed != h.selected:
				h.armed = h.selected
			case kind == "instance":
				next := h.remove(row.owner)
				h.selected = next.snapshot.root.ID()
				h.armed = ""
			default:
				reply := make(chan instanceCloseResult, 1)
				row.owner.closeRequests <- instanceCloseRequest{row.agent, reply}
				h.closing = reply
				h.armed = ""
				// A subagent follows its parent or another branch in the list.
				// If the close fails, keep the original selection for retry.
				h.closePrevious = h.roster[idx-1].agent.ID
			}
		}
	case ev.key == 27 && len(h.search.text) > 0:
		h.search = composer{}
	case ev.key == 27 || ev.key == 24 || ev.key == 3:
		h.focus(h.active)
		return ""
	case ev.key == up && idx > 0:
		h.selected = h.roster[idx-1].agent.ID
	case ev.key == up && idx == 0:
		row := h.roster[idx]
		h.focus(row.owner)
		return row.agent.ID
	case ev.key == down && idx+1 < len(h.roster):
		h.selected = h.roster[idx+1].agent.ID
	case ev.pasted || ev.submit || ev.key == '\r':
		if s := strings.TrimSpace(ev.line); !ev.pasted && s != "" {
			n, err := strconv.Atoi(s)
			if err != nil {
				return ""
			}
			idx = n - 1
		}
		if h.raw && len(h.roster) == 0 && h.shown.owner != nil {
			h.focus(h.shown.owner)
			return h.shown.agent.ID
		}
		if idx >= 0 && idx < len(h.roster) {
			row := h.roster[idx]
			h.focus(row.owner)
			return row.agent.ID
		}
	default:
		if h.raw && (ev.key >= 32 && ev.key <= 0x10ffff || ev.key == 8 || ev.key == del || ev.key == left || ev.key == right) {
			h.search.edit(ev.key)
		}
	}
	h.drawMenu()
	return ""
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
