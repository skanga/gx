// Package terminal coordinates input, cancellation and approvals on the user's terminal.
package terminal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/rivo/uniseg"
	"unicode"
	"unicode/utf8"

	"gx/internal/agent"
	"gx/internal/attachment"
	"gx/internal/debugtrace"
	"gx/internal/gateway"
	"gx/internal/googleauth"
	"gx/internal/mcp"
	"gx/internal/model"
	commandmonitor "gx/internal/monitor"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/rex"
	"gx/internal/session"
	"gx/internal/syntax"
	"gx/internal/upgrade"
	"gx/internal/workspace"
)

// ExitSignal reports the signal to deliver after the session and terminal close.
type ExitSignal syscall.Signal

func (s ExitSignal) Error() string { return syscall.Signal(s).String() }

const modHelp = "/mods [list|show|add|update|enable|disable|remove]  Manage installed mods\n"

// Command order also breaks ties in slash completion, as in the fx registry.
const help = `/help                 Show commands and keys
/clear                Clear the screen and start a fresh session
/new                  Start a fresh session
/reset                Reset the current session context
/resume [session-id]  Continue an earlier session
/launch [profile]     Open another independent conversation
/close                Close the current conversation
/agents               Switch between open conversations
/rename <title>       Name the current session
/fork                 Fork before a prompt and edit it
/login [provider]     Choose a provider or switch Vercel teams
/logout [codex|vercel|grok|google] [--disconnect]  Sign out locally or revoke Google access
/provider [name]      Choose a model connection (/login also opens the picker)
/stats                Show terminal rendering counters
/usage                Browse account usage by period and model
/status               Show current session and connection details
/image <path>         Attach a file to your next message
/images [clear]       List or clear pending images
/model [id [effort [speed]]]  Pick a model or switch directly
/effort [level]       Choose a reasoning level for the current model
/permissions [ask|auto|full-access|reset|remember|revoke]  Change permission mode or manage saved rules
/allowlist [view [effective|workspace|global]|[workspace|global] add|remove|reset ...]  Manage trusted commands, tools, and URLs
/undo                 Undo the latest tracked file operation
/mcp [list|show|add|remove|login|logout|approve|reject]  Manage MCP servers, logins, and project approvals
/hook [list|show|trust|untrust|enable|disable|test|log]  Inspect, trust, and test hooks
` + modHelp + `/skills [list|add|install|show|create|remove|path] [name|url|path]  Browse and manage skills. Use $ to search
/copy [all|target]    Copy the latest reply or a named excerpt
/feedback             Open the gx feedback form
/trace                Save a diagnostic report and copy the file on macOS
/compact              Compact earlier conversation turns
/settings             Browse and change preferences
/credits              Show Vercel AI Gateway credits
/paste                Attach an image from the local macOS clipboard
/fast [on|off]        Toggle priority service for supported models
/ultrafast [on|off|status]  Request the Gateway Ultrafast tier
/statusline [context|session|workspace]  Choose which status line items appear
/sound [on|off|max]   Toggle sounds and terminal bells
/theme [name]         Show or change the terminal theme
/workspace [list|add PATH|remove PATH|clear]   Manage additional directories
/shell reload         Reload startup files for the next shell command
/sandbox setup        Choose the Vercel team and project for remote commands
/trust [yes]          Review and trust project hooks and MCP servers
/version              Show the gx build version
/quit                 Save and exit
/diff                 Review this session's edits
/mode [mode]          Show or change auto, ask, full-access
/exit                 Save and exit

Enter sends input. Esc cancels an approval. Press Esc twice to interrupt a turn or clear a draft.
Ctrl-C interrupts a turn or clears a draft. Press it twice within three seconds to exit.
Ctrl-O opens the full transcript.
Shift+Tab cycles permission modes. Ctrl-P opens the model picker and preserves your draft. Ctrl-T cycles advertised reasoning levels. Up/Down recall history. Left/Right move the cursor. Ctrl/Alt+Left/Right or Alt+B/F move by word. Home/End jump to either end.
On Unix, Alt+Backspace and Alt+D delete backward and forward by word. Ctrl-Y restores the last Ctrl-U, Ctrl-K or Ctrl-W cut. Ctrl-W erases a whitespace-delimited word and Ctrl-D exits at an empty prompt.
`

type question struct {
	openedAt     time.Time
	showOnParent bool
	modelPicker  *sessionPicker
	returnChild  string
	advanceModel func(*sessionPicker) *sessionPicker
	submitModel  func(chan string)
	replyDraft   *composer
	agentName    string
	childID      string
	approval     *approvalMenu
	prefix       string
	batch        *questionBatch
	ctx          context.Context
	text         string
	status       string
	response     chan string
}

func (q *question) childRecoveryCard() bool {
	return q != nil && q.batch != nil && slices.Contains(q.batch.recoveryActions, openWaitingChild)
}

func (q *question) childRecoveryHint() string {
	_, reason, _ := strings.Cut(q.batch.entries[0].Text, ": ")
	if q.batch.recoveryActions[0] == changeRequestModel {
		return reason + " · Enter to change model · Esc to cancel"
	}
	return reason + " · Enter to retry · Esc to cancel"
}

func (q question) visibleIn(pager *transcriptPager) bool {
	if q.showOnParent || pager == nil || pager.agents == nil || (q.approval == nil && q.childID == "") {
		return true
	}
	list := pager.agents
	return !list.browsing && list.selected == q.childID
}

// HostTerminal supplies the device operations of an embedded terminal.
type HostTerminal struct {
	Size    func() (int, int)
	Resized <-chan struct{}
	Ready   func()
}

func (t *Terminal) size() (int, int, error) {
	if t.Host != nil {
		w, h := t.Host.Size()
		return w, h, nil
	}
	return term.GetSize(t.fd)
}

type Terminal struct {
	Host                 *HostTerminal
	ConfigWarnings       []string
	counters             renderCounters
	folderReview         *profile.FolderHookReview
	instance             *terminalInstance
	drawnActivity        agent.ActivityNote
	joinForSessionSwitch func() (int, error)

	savingCredential    bool
	modelCommits        uint64
	settingCheck        settingCheck
	sessionHooks        agent.SessionHooks
	ExplicitProvider    string
	HookCommand         func(context.Context, string, []string, io.Writer) error
	ModCommand          func(context.Context, string, []string, io.Writer) error
	ProgramResume       *ProgramResume
	ProviderNames       []string
	NewProvider         func(string) *provider.Client
	launchModel         string
	profileModel        string
	UltrafastOverride   *bool
	FastOverride        *bool
	fastDefault         bool
	requestSpeed        atomic.Pointer[speedDefaults]
	defaultBinding      string
	overrideModel       string
	LaunchDefaults      LaunchDefaults
	PickSession         bool
	PickProfile         bool
	Model               string
	InitialPrompt       string
	images              []model.Image
	Agent               *agent.Agent
	Storage, Repo       string
	Version             string
	Build               upgrade.Build
	Updates             <-chan string
	Relaunch            *RelaunchRequest
	checkInterrupted    bool
	continueUpdate      bool
	upgradeRelaunch     bool
	updateLabel         string
	sessionTitles       bool
	sound               profile.Sound
	messageBackground   bool
	terminalBG          *terminalBackground
	slashMenuCategories bool
	collapseTools       bool
	group               toolGroup
	lastFetchFailure    *fetchFailure
	waitingGroups       []*toolGroup
	rexSessionRename    bool
	monitorCount        int
	monitorsStopped     bool
	statusItems         map[string]bool
	workspaceLabel      string
	contextLabel        string
	mcpStatuses         mcp.CompletionStatuses
	Out                 io.Writer
	mu                  sync.Mutex
	questions           chan question
	raw                 bool
	fd                  uintptr
	compactionFeedback  string
	escapeHint          string
	exitDeadline        time.Time
	frameTrace          debugtrace.Trace
	frameAbove          int
	frame               string
	tail                strings.Builder
	lineOpen            bool
	markdownOutput      *os.File
	backgroundLight     *bool
	themeName           string
	themePalette        *syntax.Palette
	themes              liveThemeCatalog
	themeSettings       profile.ThemeFiles
	themeFiles          profile.ThemeFiles
	themeShown          string
	assistantStream     *replyStream

	resumeWrites       *resumeOutput
	display            transcriptDisplay
	progress           turnStatus
	activeReply        *replyStream
	approvalScreenOpen bool
	viewerOpen         bool
	inlineAgents       bool
	viewerThemeChanged bool
	viewerOutput       strings.Builder
}

// Terminal protocol messages bypass transcript rendering and share its output lock.
func (t *Terminal) writeControl(s string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, err := io.WriteString(t.Out, s)
	return err
}

func syncUpdatesEnabled() bool {
	switch strings.ToLower(os.Getenv("GX_SYNC_UPDATES")) {
	case "1", "true", "on":
		return true
	case "0", "false", "off":
		return false
	}
	return os.Getenv("TERM") != "dumb"
}

func inTmux() bool {
	_, ok := os.LookupEnv("TMUX")
	return ok
}

func enableInputModes(pasteEvents bool) string {
	if inTmux() {
		return "\x1b[>4;2m\x1b[?2004h"
	}
	modes := "\x1b[>4;2m\x1b[>1u\x1b[?2004h"
	if pasteEvents {
		modes += "\x1b[?5522h"
	}
	return modes
}

func disableInputModes() string {
	if inTmux() {
		return "\x1b[?2004l\x1b[>4;0m"
	}
	return "\x1b[?2004l\x1b[?5522l\x1b[<u\x1b[>4;0m"
}

// Apple Terminal uses RIS to clear its own scrollback. A multiplexer
// owns the outer terminal modes and handles the standard history clear.
func resizeResetPrefix(pasteEvents, themeReports bool) string {
	if inTmux() || os.Getenv("TERM_PROGRAM") != "Apple_Terminal" {
		return ""
	}
	prefix := "\x1bc" + enableInputModes(pasteEvents)
	if themeReports {
		prefix += enableThemeReports
	}
	return prefix
}

func (t *Terminal) writePanel(body string) error {
	if syncUpdatesEnabled() {
		body = "\x1b[?2026h" + body + "\x1b[?2026l"
	}
	return t.writeControl(body)
}

func manualCompactionNotice(name string, raw bool) string {
	if !model.FromOpenAIOrAnthropic(name) {
		return ""
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '�'
		}
		return r
	}, name)
	key := "Ctrl-C"
	if raw {
		key = "Esc"
	}
	return fmt.Sprintf("Compaction can drop the saved thinking of %s, so the next reply may miss some context. Press %s to cancel.", name, key)
}

func opStatusFailed(status string) bool { return status != "" && status != "completed" }

func (t *Terminal) printToolResult(s string, failed bool) {
	s = clean(s)
	slot := "tool_stdout"
	if failed {
		slot = "tool_stderr"
	}
	render := func(int) string {
		if t.themePalette == nil {
			return s
		}
		lines := strings.Split(s, "\n")
		for i := range lines {
			lines[i] = t.themePalette.Paint(slot, lines[i])
		}
		return strings.Join(lines, "\n")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.printWithLayoutLocked(render(t.display.width), render)
}

func (t *Terminal) banner() {
	t.print("gx · " + t.Agent.PermissionMode() + " · /help for commands\n")
}

func (t *Terminal) print(s string) {
	t.printRendered(clean(s))
}

// printRendered accepts display text containing only terminal controls generated by gx.
func (t *Terminal) printRendered(s string) {
	t.printWithLayout(s, nil)
}

func (t *Terminal) printWithLayout(s string, layout func(int) string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.printWithLayoutLocked(s, layout)
}

func (t *Terminal) printWithLayoutLocked(s string, layout func(int) string) {
	if strings.TrimSpace(s) != "" {
		t.flushGroupLocked()
	}
	if t.raw {
		t.display.append(s, layout)
	}
	t.printLocked(s)
}

func (t *Terminal) printLocked(s string) {
	if t.viewerOpen {
		t.viewerOutput.WriteString(s)
		return
	}
	t.clearProgressLocked()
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
		t.eraseFrame()
	}
	// Bound device writes even when one rendered row or table exceeds a
	// replay batch. Keep UTF-8 intact for hosts decoding each write.
	const maxWrite = 160 * 1024
	wire := strings.ReplaceAll(s, "\n", "\r\n") + t.frame
	for len(wire) > maxWrite {
		end := maxWrite
		for end > maxWrite-utf8.UTFMax+1 && !utf8.RuneStart(wire[end]) {
			end--
		}
		if _, err := io.WriteString(t.Out, wire[:end]); err != nil {
			return
		}
		wire = wire[end:]
	}
	if len(wire) > 0 {
		io.WriteString(t.Out, wire)
	}
	if s != "" {
		t.lineOpen = !strings.HasSuffix(s, "\n")
	}
}

// Keep worker output out of the shell until fg has restored the job.
func (t *Terminal) suspend(fd uintptr, cooked **term.State, clear string, pasteEvents bool, events <-chan inputEvent, pending *chan inputEvent) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearProgressLocked()
	if t.viewerOpen {
		fmt.Fprint(t.Out, t.leaveViewer())
		t.resumeWrites.alternateScreen(false)
	} else if t.frame != "" {
		t.eraseFrame()
	}
	if t.resumeWrites != nil {
		if err := t.resumeWrites.finish(); err != nil {
			return err
		}
	}
	fmt.Fprint(t.Out, clear, disableInputModes())
	if err := term.Restore(fd, *cooked); err != nil {
		return err
	}
	if err := stopForJobControl(); err != nil {
		return err
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	*cooked = state
	fmt.Fprint(t.Out, enableInputModes(pasteEvents))
	t.refreshBackgroundLocked(events, pending)
	// The shell may have printed or resized the screen while gx was stopped.
	// Paint from the saved transcript rather than moving over the shell's rows.
	fmt.Fprint(t.Out, "\x1b[H\x1b[2J")
	t.frame, t.frameAbove, t.lineOpen = "", 0, false
	t.display.painted, t.display.next = "", len(t.display.entries)
	if w, h, err := t.size(); err == nil && w > 0 && h >= 2 {
		t.repaintTranscriptLocked(w, h, 1, nil)
		t.viewerOutput.Reset()
	}
	if t.viewerOpen {
		t.resumeWrites.alternateScreen(true)
		fmt.Fprint(t.Out, t.enterViewer())
	}
	return nil
}

func (t *Terminal) fastBinding() string {
	c, ok := t.Agent.Provider.(*provider.Client)
	if !ok {
		return ""
	}
	return profile.FastBinding(c.ConnectionID(), t.Model)
}

func (t *Terminal) hasFastIndicator() bool {
	if strings.HasSuffix(t.Model, "-fast") {
		return true
	}
	if t.FastOverride != nil {
		return *t.FastOverride && t.Model == t.overrideModel
	}
	enabled, binding := t.fastDefault, t.defaultBinding
	if saved, model := t.Agent.Session.FastPreference(); saved != nil {
		enabled, binding = *saved, model
	} else if t.temporaryModel(t.Model) {
		return false
	}
	return enabled && binding != "" && binding == t.fastBinding()
}

func (t *Terminal) draw(prefix string, c *composer) { t.drawComposer(prefix, c, nil) }

func (t *Terminal) drawComposer(prefix string, c *composer, picker *sessionPicker) {
	if !t.raw {
		t.mu.Lock()
		defer t.mu.Unlock()
		fmt.Fprint(t.Out, prefix)
		return
	}
	if c.approval.fullScreen(t) {
		if !t.viewerOpen || t.approvalScreenOpen {
			t.drawApprovalScreen(c)
		}
		return
	}
	if t.approvalScreenOpen && c.approval != nil && c.approval.command != nil {
		t.closeTranscript()
	}
	width, height, err := t.size()
	if err != nil || width < 1 {
		width, height = 80, 24
	}
	if m := c.approval; m != nil && (m.command != nil || m.selected != len(m.choices)-1) {
		prefix = "Allow? "
	}
	isDraft := prefix == "gx> "
	permission := ""
	if isDraft && t.Model != "" && t.Agent != nil && t.Agent.Session != nil {
		label := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '�'
			}
			return r
		}, t.Model)
		if effort := t.Agent.Session.ReasoningEffort(); effort != "" && effort != "auto" {
			label += " · " + effort
		}
		if t.hasFastIndicator() || t.ultrafastMode() {
			label += " · ⚡︎"
		}
		mode := t.Agent.PermissionMode()
		if mode == "full-access" {
			mode = "full access"
		}
		if mode != "" && uniseg.StringWidth(mode+" · "+label+"  "+prefix)+12 < width {
			permission = mode
			label = mode + " · " + label
		}
		decorated := label + "  " + prefix
		if uniseg.StringWidth(decorated)+12 < width {
			prefix = decorated
		}
	}
	if isDraft && height < 2 && t.instance != nil {
		if n, count := t.instance.position(); count > 1 {
			prefix = fmt.Sprintf("gx %d/%d · %s", n, count, prefix)
		}
	}
	if picker != nil && picker.label == "Fork" && width < 42 {
		prefix = ""
	} else if uniseg.StringWidth(prefix) >= width {
		prefix = ">"
	}
	available := max(0, width-uniseg.StringWidth(prefix)-1)
	var palette syntax.Palette
	if t.themePalette != nil {
		palette = *t.themePalette
	}
	firstPrefix := prefix
	continuation := strings.Repeat(" ", min(2, max(0, width-1)))
	active := 0
	var draft string
	wrapped := false
	var back int
	if isDraft {
		if width < 3 {
			prefix = ""
			firstPrefix = ""
		}
		available = max(1, width-uniseg.StringWidth(prefix))
		c.pageRows = draftPageRows(height)
		c.layoutDraft(width, available)
		wrapped = len(c.rows) > 1 || c.rows[0].width > available
		if wrapped && width >= 3 {
			firstPrefix = "┃ "
			prefix = firstPrefix
			available = c.rows[0].width
			continuation = "┃ "
		}
		active = draftRowAt(c.rows, c.cursor)
		c.visibleFirst, c.visibleLast = active, active
		c.firstPrefixCells = uniseg.StringWidth(firstPrefix)
		row := c.rows[active]
		if active > 0 {
			prefix = continuation
			available = row.width
		}
		draft = c.displayRow(row, palette)
		column := min(blockWidth(c.rowSegment(row, c.cursor, syntax.Palette{})), blockWidth(draft))
		back = blockWidth(draft) - column
	} else {
		c.rows = nil
		draft, back = c.draftViewport(c.cursor, available, palette)
	}
	hint := ""
	if c.keyProvider != "" && len(c.text) == 0 {
		hint = "Paste or type a key"
	}
	if picker != nil && picker.label == "Fork" {
		hint = picker.forkHint(available)
	}
	if isDraft && c.inline != nil {
		suffixWidth := available - blockWidth(draft)
		if c.inline.pasted && c.cursor != c.skillQueryEnd(c.inline.start) {
			suffixWidth = 0
		}
		hint = c.inline.visibleSuffix(suffixWidth)
	}
	if len(c.workspaceActions) > 0 {
		var row composer
		row.set(fmt.Sprintf("  [%d/%d] %s", c.workspaceAction+1, len(c.workspaceActions), c.workspaceActions[c.workspaceAction]))
		row.cursor = 0
		hint, _ = row.viewport(available / 2)
	}
	c.slash.suffixVisible = false
	if isDraft && hint == "" && c.files == nil && c.slash.suffix != "" {
		space := available - blockWidth(draft)
		if space > 0 {
			// Built-in command names use ASCII, one cell per byte.
			hint = c.slash.suffix[:min(space, len(c.slash.suffix))]
			c.slash.suffixVisible = true
		}
	}
	if isDraft && t.escapeHint != "" {
		hint = t.escapeHint[:min(available, len(t.escapeHint))]
	}
	if isDraft && !t.exitDeadline.IsZero() {
		const exitHint = "press Ctrl+C again to exit"
		hint = exitHint[:min(available, len(exitHint))]
	}
	hint = clipPanelText(hint, max(0, available-blockWidth(draft)))
	hintWidth := uniseg.StringWidth(hint)
	displayPrefix := prefix
	if isDraft && strings.HasSuffix(prefix, "⚡︎  gx> ") && t.ultrafastMode() && t.colorEnabled() {
		displayPrefix = strings.TrimSuffix(prefix, "⚡︎  gx> ") + "\x1b[38;2;255;204;0m⚡︎\x1b[0m  gx> "
	}
	if permission != "" && permission != "ask" && t.colorEnabled() && strings.HasPrefix(displayPrefix, permission+" · ") {
		displayPrefix = palette.Paint("permission_auto", permission) + displayPrefix[len(permission):]
	}
	if wrapped && width >= 3 {
		rail := palette.Paint("hint", "┃") + " "
		firstPrefix, displayPrefix, continuation = rail, rail, rail
	}
	frame := displayPrefix + draft
	if hint != "" {
		frame += palette.Paint("hint", hint)
		back += hintWidth
	}
	rows := c.files.rows(width-1, height-1, palette)
	if c.keyProvider != "" {
		rows = keyPromptRows(c.keyProvider, width-1, height-1, palette)
	}
	if (isDraft || picker != nil) && len(rows) == 0 && height > 1 {
		menuHeight := min(8, max(1, height-10-max(0, len(c.rows)-1)))
		if picker != nil && picker.label == welcomeLabel {
			rows = picker.welcomeRows(width-1, height-1, palette)
		} else if picker != nil && picker.label == "Fork" {
			rows = picker.forkRows(max(1, width-1), min(25, height-1), palette)
		} else if picker != nil && picker.label == "Model" {
			rows = picker.modelRows(width-1, min(24, height-1), palette)
		} else if picker != nil && picker.label == "Resume" {
			picker.resumePageSize = resumePageLimit(height)
			rows = picker.resumeMenuRows(width, min(22, height-1), palette, time.Now())
		} else if picker != nil && picker.label == "Skills" {
			rows = picker.skillRows(width-1, menuHeight, palette)
		} else {
			rows = c.inline.rows(width-1, menuHeight, palette)
		}
	}
	if c.approval != nil && c.approval.command != nil {
		rows = c.approval.inlineCommandRows(width, height-1, string(c.text), c.approval.command.title, palette)
	} else if c.approval != nil {
		rows = c.approval.rows(width-1, height-1, string(c.text), palette)
	}
	if c.slash.copySnapshot != nil && !c.slash.dismissed {
		c.checkCopySnapshot()
	}
	if len(c.slash.items) > 0 || (c.slash.copySnapshot != nil || c.slash.effortHasLevels || c.slash.modelNotice != "") && !c.slash.dismissed {
		menuHeight := height - 1
		if isDraft && c.slash.command == "" {
			menuHeight -= max(0, min(len(c.rows), c.pageRows)-1)
		}
		rows = c.slash.rows(width-1, menuHeight, palette, t.slashMenuCategories)
	}
	// Use the available rows around the active line. The frame ends with
	// the cursor on that line so editing and streamed output can coexist.
	var above []string
	if picker != nil && picker.stageMenu() {
		limit := min(16, height-1)
		if picker.label == "Effort" {
			limit = height - 1
		}
		above = picker.stageRows(width-1, limit, palette)
		if len(above) > 0 {
			frame = strings.Join(above, "\r\n") + "\r\n" + frame
		}
	}
	if isDraft && t.Agent != nil {
		t.drawnActivity = t.hiddenActivity("")
	}
	if isDraft && height > 1 {
		spare := max(0, height-1-len(rows))
		var feedback []string
		statusText := t.compactionFeedback
		if t.savingCredential {
			statusText = "Saving API key… You can keep typing."
		}
		if statusText == "" && t.updateLabel != "" {
			statusText = "Update ready · restart gx to use " + t.updateLabel
			if t.Relaunch != nil {
				statusText = "update ready: ctrl+g to reload · " + t.updateLabel
				if t.instance != nil && t.instance.host.restartWaiting.Load() != nil {
					statusText = "update ready · restarts when idle · ctrl+g cancel · /quit skip"
					if (t.Agent.Session.HasPendingTurn() || t.Agent.Session.HasPendingChildTasks()) && !t.instance.Paused(t.Agent.Session.ID()) {
						statusText = "update ready · restarts when the turn stops · ctrl+g cancel · esc esc stop turn · /quit skip"
					}
				}
			}
		}
		if pending := t.settingCheck.status(); pending != "" {
			statusText = pending
		}
		if statusText != "" && spare > 0 {
			feedback = wrapRows(statusText, max(1, width-1))
			feedback = feedback[:min(spare, len(feedback))]
			spare -= len(feedback)
		}
		if spare > 0 && len(t.images) > 0 {
			var images []string
			for i, img := range t.images {
				images = append(images, fmt.Sprintf("[Image %d] %s", i+1, clean(img.Name)))
			}
			feedback = append(feedback, clipPanelText(strings.Join(images, " · "), width-1))
			spare--
		}
		var number, total int
		if t.instance != nil {
			number, total = t.instance.position()
		}
		if spare > 0 && t.Agent != nil && t.Agent.Session != nil && (total > 1 || len(t.Agent.Session.OpenChildNames()) > 0) {
			shortcut := agentSwitchKey(c, len(t.images) != 0)
			if wait := subagentWaitLabel(t.drawnActivity, shortcut); wait != "" && spare > 1 {
				feedback = append(feedback, palette.Paint("statusline", clipPanelText(wait, width-1)))
				spare--
			}
			indicator := agentDraftShortcut(shortcut)
			if total > 1 {
				indicator = fmt.Sprintf("gx %d/%d %s", number, total, shortcut)
			}
			label := withActivityNote(indicator, t.drawnActivity, width-1)
			if total > 1 && t.drawnActivity.Text != "" {
				text := t.drawnActivity.Text + " · " + indicator
				if uniseg.StringWidth(text) <= width-1 {
					label = text
				}
			}
			feedback = append(feedback, palette.Paint("statusline", label))
			spare--
		}
		if spare > 0 && (t.monitorCount > 0 || len(t.statusItems) > 0 || t.mcpStatuses.Attention() != "") {
			if line := t.statusSegments(width); line != "" {
				segments := []string{line}
				clipPanelLines(segments, width-1)
				feedback = append(feedback, palette.Paint("statusline", segments[0]))
				spare--
			}
		}
		spare = min(spare, c.pageRows-1)
		top, bottom := active, active
		var below []string
		for top > 0 && spare > 0 {
			top--
			lead := continuation
			if top == 0 {
				lead = firstPrefix
			}
			above = append(above, lead+c.displayRow(c.rows[top], palette))
			spare--
		}
		for bottom+1 < len(c.rows) && spare > 0 {
			bottom++
			below = append(below, continuation+c.displayRow(c.rows[bottom], palette))
			spare--
		}
		c.visibleFirst, c.visibleLast = top, bottom
		slices.Reverse(above)
		if top > 0 && wrapped && width >= 3 {
			hidden := palette.Paint("hint", "┃↑")
			if len(above) > 0 {
				above[0] = hidden + strings.TrimPrefix(above[0], continuation)
			} else {
				frame = hidden + strings.TrimPrefix(frame, displayPrefix)
			}
		}
		above = append(feedback, above...)
		if len(above) > 0 {
			frame = strings.Join(above, "\r\n") + "\r\n" + frame
		}
		rows = append(below, rows...)
	}
	if len(rows) > 0 {
		frame += "\r\n" + strings.Join(rows, "\r\n") + fmt.Sprintf("\r\x1b[%dA", len(rows))
		if col := uniseg.StringWidth(prefix) + blockWidth(draft) + hintWidth - back; col > 0 {
			frame += fmt.Sprintf("\x1b[%dC", col)
		}
	} else if back > 0 {
		printed := uniseg.StringWidth(prefix) + blockWidth(draft) + hintWidth
		back = min(printed, width-1) - min(printed-back, width-1)
		if back > 0 {
			frame += fmt.Sprintf("\x1b[%dD", back)
		}
	}
	t.paintFrame(frame, len(above), width, height)
}

func (t *Terminal) paintFrame(frame string, above, width, height int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.viewerOpen {
		return
	}
	t.clearProgressLocked()
	rows := strings.Count(frame, "\n") + 1
	if t.frameTrace.Out != nil {
		t.frameTrace.Line("frame_plan", "build cols=%d rows=%d resize=%t", width, height, width != t.display.width || height != t.display.height)
		t.frameTrace.Line("frame_layout", "footer_layout rows=%d cursor_row_offset=%d", rows, above)
		t.frameTrace.Line("frame_diff", "footer changed=%t previous_bytes=%d next_bytes=%d", t.frame != frame || t.frameAbove != above, len(t.frame), len(frame))
	}
	t.resizeTranscriptLocked(width, height, rows)
	var update strings.Builder
	sync := syncUpdatesEnabled()
	if sync {
		update.WriteString("\x1b[?2026h")
	}
	update.WriteString("\x1b[?25l")
	if t.lineOpen {
		t.display.append("\n", nil)
		update.WriteString("\r\n")
		t.lineOpen = false
	}
	update.WriteString(t.eraseSequence())
	update.WriteString(frame)
	if sync {
		update.WriteString("\x1b[?2026l")
	}
	update.WriteString("\x1b[?25h")
	t.frameAbove = above
	t.frame = frame
	n, err := io.WriteString(t.Out, update.String())
	if t.frameTrace.Out != nil {
		t.frameTrace.Line("frame_commit", "wire_frame bytes=%d accepted_bytes=%d complete=%t", update.Len(), n, n == update.Len() && err == nil)
	}
}

// Called under t.mu with the cursor on the active frame row.
func (t *Terminal) eraseFrame() {
	io.WriteString(t.Out, t.eraseSequence())
}

func (t *Terminal) eraseSequence() string {
	if t.frameAbove > 0 {
		return fmt.Sprintf("\x1b[%dA\r\x1b[J", t.frameAbove)
	}
	return "\r\x1b[J"
}

func (t *Terminal) hide() {
	if !t.raw {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearProgressLocked()
	if t.frame != "" {
		t.eraseFrame()
		t.frame = ""
		t.frameAbove = 0
	}
	if t.tail.Len() > 0 {
		t.display.append("\n", nil)
		fmt.Fprint(t.Out, t.tail.String(), "\r\n")
		t.tail.Reset()
	}
}

func (t *Terminal) confirm(ctx context.Context, prompt agent.ApprovalPrompt) (string, error) {
	menu := toolApprovalMenu(prompt)
	return t.awaitQuestion(question{ctx: ctx, agentName: prompt.AgentName, approval: menu, text: prompt.Text, status: menu.permissionStatus(prompt.Label), response: make(chan string, 1)})
}

func (t *Terminal) awaitQuestion(q question) (string, error) {
	t.flushGroup()
	ctx := q.ctx
	if t.raw {
		t.setPromptOpen(true)
		defer t.setPromptOpen(false)
	}
	select {
	case t.questions <- q:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case answer := <-q.response:
		return answer, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (t *Terminal) transcript() {
	for _, notice := range t.Agent.Session.TakeConversionNotices() {
		t.print(gateway.SafeLine(notice) + "\n")
	}
	t.mu.Lock()
	t.group = toolGroup{}
	t.lastFetchFailure = nil
	t.waitingGroups = nil
	t.display.resumedScrollback = t.raw
	t.mu.Unlock()
	if t.resumeWrites != nil {
		t.resumeWrites.begin()
		defer t.resumeWrites.end()
	}
	_, messages, ops := t.Agent.Session.TranscriptSince(0)
	byID := map[string]session.Operation{}
	questions := map[string]session.Operation{}
	for _, op := range ops {
		op.Call = workspace.CarriedTool(op.Call)
		if strings.HasPrefix(op.Call.Name, "mcp_") && op.Call.MCPTool == "" {
			if id, ok := t.Agent.Session.MCPToolIdentity(op.Call.Name); ok {
				op.Call.MCPServer, op.Call.MCPTool = id.Server, id.Tool
			}
		}
		byID[op.Call.ID] = op
		if op.Call.Name == "ask_user_question" && (op.Status == "completed" || op.Status == "cancelled" || op.RecordedStoppedQuestion()) {
			questions[op.Call.ID] = op
		}
	}
	lastSummary := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].TurnSummary != nil || messages[i].TranscriptInterruption != "" {
			lastSummary = i
			break
		}
	}
	var recap turnRecap
	pendingWarning, warned := false, false
	for i, m := range messages {
		op, known := byID[m.ToolCallID]
		if m.Role == "tool" && op.Status == "deferred" {
			continue
		}
		if m.Role == "tool" && known && op.DisplayError != "" {
			m.Content = op.DisplayError
			op.Call.MCPFailureCause = op.DisplayError
		}
		if t.raw && m.Role == "tool" && known {
			recap.observe(op)
		}
		if m.Role == "user" {
			warned = false
			recap = turnRecap{}
		}
		if m.Role == "tool" && op.InterruptedBeforeResult() {
			pendingWarning = true
			if op.Legacy == nil || op.Legacy.RunningAtInterruption {
				call := op.Call
				if call.Name == "ask_user_question" {
					t.flushGroup()
					t.print(stoppedQuestionRow + "\n")
				} else {
					t.observeTool(call, op.Target, "interrupted", op.Result, nil, false)
				}
			}
		} else if m.Role == "tool" && op.RecordedStoppedQuestion() {
			t.flushGroup()
			t.print(stoppedQuestionRow + "\n")
		} else if row := cancelledFXRow(op); m.InterruptedTool && m.Role == "tool" && row != "" {
			if op.Legacy.CancelledCommand {
				row += "\n" + cancelledCommandNotice
			}
			t.flushGroup()
			t.print(row + "\n")
		} else if row := ReopenedRow(reopenedID(op.Call), op.Status, op.OpenedRecord); m.Role == "tool" && row != "" {
			if t.raw {
				t.mu.Lock()
				t.group.addReopened(row, op.Status)
				t.mu.Unlock()
			} else {
				t.flushGroup()
				t.print(row + "\n")
				if op.Status != "completed" {
					t.printToolResult(m.Content+"\n", true)
				}
			}
		} else if name := subagentMessageTarget(op.Call); m.Role == "tool" && name != "" && op.Status == "completed" {
			t.flushGroup()
			t.printRendered(t.agentMessageLine(name, m.Content, op.SubagentStarted) + "\n")
		} else if m.Role == "tool" && t.groupsTool(op.Call) && known && op.Call.Name != "ask_user_question" {
			status := op.Status
			if status == "" {
				status = "completed"
				if m.ToolFailed {
					status = "failed"
				}
			}
			result := m.Content
			if op.DisplayError == "" && op.Status != "" {
				result = op.Result
			}
			t.observeTool(op.Call, op.Target, status, result, op.EditSummary(), false)
			if op.Call.Name == "shell" && i <= lastSummary {
				t.mu.Lock()
				t.group.finishChecks()
				t.mu.Unlock()
			}
			if op.Call.Name == "web_fetch" && fetchFailedStatus(status) && lastToolBeforeSummary(messages[i:]) {
				t.mu.Lock()
				t.group.explainFetchFailure(fetchReason(result))
				t.mu.Unlock()
			}
		} else if t.raw && m.Role == "assistant" && m.Gateway != nil {
			t.replayGatewayParts(m.Gateway.Parts, m.Content)
		} else if m.Content != "" && m.Role != model.SummaryRequestRole && m.Role != model.HookContextRole {
			t.flushGroup()
			q, question := questions[m.ToolCallID]
			if m.Role == "assistant" || m.Role == model.StopContinuationRole {
				t.replayAssistant(m.Content)
			} else if m.Role != "tool" || !question || q.Result != m.Content || !t.showQuestionResult(q.Status, m.Content) {
				if m.Role == "tool" {
					t.printToolResult("tool> "+m.Content+"\n", m.ToolFailed || opStatusFailed(op.Status))
				} else if m.Role == "user" || m.Role == "steering" {
					if label, body, ok := monitorMessage(m); ok {
						row := "from " + label
						if preview := statusLine(body, 120); preview != "" {
							row += " · " + preview
						}
						t.print(row + "\n")
					} else {
						t.printUserMessage(transcriptPrompt(m), m.Content, m.SkillSpans, m.Images...)
					}
				} else {
					t.print(m.Role + "> " + m.Content + "\n")
				}
			}
		}
		for _, call := range m.Calls {
			if byID[call.ID].Status == "deferred" || byID[call.ID].InterruptedBeforeResult() || m.InterruptedTool && cancelledFXRow(byID[call.ID]) != "" {
				continue
			}
			if _, ok := byID[call.ID]; !ok {
				byID[call.ID] = session.Operation{Call: workspace.CarriedTool(call)}
			}
			if _, question := questions[call.ID]; !question && !t.groupsTool(byID[call.ID].Call) {
				if op := byID[call.ID]; op.Call.Name == "web_fetch" {
					t.print(fetchTranscriptRow(op.Call.Arguments, op.Status) + "\n")
				} else {
					t.print(fmt.Sprintf("[%s] %s\n", call.Name, call.Arguments))
				}
			}
		}
		if pendingWarning && (i+1 == len(messages) || messages[i+1].Role != "tool") {
			t.flushGroup()
			t.print("⚠ gx stopped before this turn finished\n")
			pendingWarning, warned = false, true
		}
		if m.InterruptedReply != "" {
			t.flushGroup()
			t.replayAssistant(m.InterruptedReply)
		}
		if notice := restoredInterruptionNotice(messages, i, op); notice != "" {
			t.flushGroup()
			t.print(notice + "\n")
		}
		if m.TurnSummary != nil {
			if t.raw && m.Role == "assistant" {
				t.showTurnRecap(recap, *m.TurnSummary)
			}
			recap = turnRecap{}
		}
	}
	t.flushGroup()
	if !warned && t.Agent.Session.StoppedBeforeFinish() {
		t.print("⚠ gx stopped before this turn finished\n")
	}
	for _, id := range t.Agent.EndedTerminals() {
		t.print("[terminal " + id + " ended with its gx session]\n")
	}
}

func (t *Terminal) showSessionNotice(action string) {
	title, _ := t.Agent.Session.DisplayMetadata()
	var notice strings.Builder
	fmt.Fprintf(&notice, "* session %s: ", action)
	for _, r := range title {
		if unicode.IsControl(r) {
			notice.WriteString(gateway.SafeLine(string(r)))
		} else {
			notice.WriteRune(r)
		}
	}
	notice.WriteByte('\n')
	t.print(notice.String())
}

func (t *Terminal) clearSessionScreen() error {
	if t.raw {
		return t.writeControl("\x1b[0m\x1b[2J\x1b[3J\x1b[H")
	}
	return nil
}

func (t *Terminal) resume(id string) error {
	if id == "" {
		return errors.New("no earlier session in this repository")
	}
	if id != t.Agent.Session.ID() {
		next, err := session.OpenID(t.Storage, t.launchDirectory(), id)
		if err != nil {
			return err
		}
		if err := t.switchSession(next); err != nil {
			return err
		}
	}
	return t.presentResumedSession()
}

func (t *Terminal) presentResumedSession() error {
	if err := t.clearSessionScreen(); err != nil {
		return err
	}
	t.showSessionNotice("resumed")
	t.transcript()
	return nil
}

func (t *Terminal) switchSession(next *session.Session) error {
	next.SetLaunchEffort(t.LaunchDefaults.Effort)
	if current, ok := t.Agent.Provider.(*provider.Client); ok && provider.ShouldRestoreSessionConnection(next.SavedConnection(), t.ExplicitProvider) {
		target, err := provider.RestoreSessionClient(next.SavedConnection(), current, t.ProviderNames, t.NewProvider)
		if err != nil {
			next.Close()
			return err
		}
		if target != current {
			return t.activateSessionWithProvider(next, cmp.Or(t.launchModel, target.SavedModel(next)), target, "")
		}
	}
	id := t.resumedModel(next)
	if c, ok := t.Agent.Provider.(*provider.Client); ok && provider.OverridesSessionConnection(next.SavedConnection(), t.ExplicitProvider) {
		return t.activateSessionWithProvider(next, id, c, c.SessionConnectionID())
	}
	return t.activateSession(next, id)
}

// Keep a launch override on the client and the underlying model preference in the session.
func (t *Terminal) durableStartupModel(c *provider.Client) string {
	s := t.Agent.Session
	if t.launchModel == "" || provider.OverridesSessionConnection(s.SavedConnection(), t.ExplicitProvider) {
		return t.Model
	}
	if id := cmp.Or(c.SavedModel(s), s.AgentProfile().Model, t.profileModel); id != "" {
		return id
	}
	if c.Protocol == "gateway" {
		return provider.GatewayDefaultModel
	}
	if c.Protocol == "google" && c.Connection == nil {
		return provider.GoogleDefaultModel
	}
	return ""
}

func (t *Terminal) resumedModel(next *session.Session) string {
	if t.launchModel != "" {
		return t.launchModel
	}
	if c, ok := t.Agent.Provider.(*provider.Client); ok {
		if t.ExplicitProvider == "" || c.Protocol == "chat" && t.profileModel == "" {
			if id := c.SavedModel(next); id != "" {
				return id
			}
		}
		if t.profileModel == "" && c.Protocol == "gateway" {
			return provider.GatewayDefaultModel
		}
		return t.profileModel
	}
	return t.Model
}

func (t *Terminal) activateSession(next *session.Session, modelID string) error {
	client, _ := t.Agent.Provider.(*provider.Client)
	return t.activateSessionWithProvider(next, modelID, client, "")
}

func (t *Terminal) activateSessionWithProvider(next *session.Session, modelID string, client *provider.Client, newBinding string) error {
	if err := next.TrackLive(modelID); err != nil {
		next.Close()
		return err
	}
	stopped := 0
	if t.joinForSessionSwitch != nil {
		var err error
		stopped, err = t.joinForSessionSwitch()
		if err != nil {
			next.Close()
			return err
		}
	}
	w := t.Agent.Workspace
	hadMonitors := w != nil && w.Monitors != nil && w.Monitors.Count() > 0
	if hadMonitors {
		if err := w.Monitors.StopAll(context.Background()); err != nil {
			next.Close()
			return err
		}
	}
	// A failed switch must not rebind either conversation to a different provider.
	if newBinding != "" {
		if err := next.SetModel(newBinding, modelID); err != nil {
			next.Close()
			return err
		}
	}
	t.settingCheck.stop()
	previous := t.Agent.Session
	t.sessionHooks.End(t.Agent, "other")
	if w != nil && w.Monitors != nil {
		t.monitorsStopped = t.monitorsStopped || hadMonitors
		w.Monitors = workspace.NewMonitors(t.Storage, next.ID())
		t.monitorCount = 0
	}
	if client != nil {
		if current, _ := t.Agent.Provider.(*provider.Client); current != client {
			client.Routing = t.Agent.Workspace.Routing.With(client.Routing)
			client.ReasoningEffort = func() string { return t.Agent.Session.ReasoningEffort() }
			t.Agent.Provider = client
			// Launch overrides span resumed conversations. Keep the saved model
			// separate so a temporary selection never becomes the session default.
			t.profileModel = client.SavedModel(next)
		}
		client.SelectModel(modelID)
	}
	t.Model = modelID
	_ = commandmonitor.NewLogDirectory(t.Storage, previous.ID()).Remove()
	t.Agent.Workspace.RebindShellReplays(next.NewShellReplay)
	t.Agent.MCP.Close()
	t.Agent.ClearChildScreenModes()
	t.Agent.Session = next
	if client != nil {
		t.bindRequestSpeed(client, next)
	}
	t.refreshContextLabel()
	if t.Agent.MCP != nil {
		t.Agent.MCP.AgentServers = next.AgentProfile().Servers
	}
	t.mu.Lock()
	t.display.reset()
	t.group = toolGroup{}
	t.lastFetchFailure = nil
	t.waitingGroups = nil
	t.mu.Unlock()
	t.Agent.ClearGrants()
	if err := previous.Close(); err != nil {
		t.print("Could not finish closing the earlier session: " + err.Error() + "\n")
	}
	if stopped == 1 {
		t.print("Stopped 1 running subagent task. The subagent stays in the previous session.\n")
	} else if stopped > 1 {
		t.print(fmt.Sprintf("Stopped %d running subagent tasks. The subagents stay in the previous session.\n", stopped))
	}
	return nil
}

func (t *Terminal) activateProvider(next *provider.Client, gatewaySource string, vercel *gateway.VercelActivation) error {
	next.Routing = t.Agent.Workspace.Routing.With(next.Routing)
	connection, id := next.ConnectionID(), next.SelectedModel()
	explicitGoogle := next.Protocol == "google" && next.Connection == nil && next.GoogleCredentialSource != ""
	if explicitGoogle {
		if err := profile.SelectGoogleSource(t.Storage, connection, id, next.GoogleCredentialSource); err != nil {
			return err
		}
	} else if gatewaySource != "" && vercel == nil {
		if err := profile.SelectGatewaySource(t.Storage, connection, id, gatewaySource); err != nil {
			return err
		}
	}
	if err := t.Agent.Session.SetModel(next.SessionConnectionID(), id); err != nil {
		return err
	}
	next.ReasoningEffort = func() string { return t.Agent.Session.ReasoningEffort() }
	t.UltrafastOverride = nil
	t.Model, t.Agent.Provider = id, next
	t.refreshContextLabel()
	t.launchModel, t.profileModel = "", id
	t.FastOverride = nil
	t.bindRequestSpeed(next, t.Agent.Session)
	t.Agent.ClearGrants()
	if gatewaySource == "" && !explicitGoogle && vercel == nil {
		if err := profile.SelectProvider(t.Storage, next.Protocol, connection, id); err != nil {
			t.print("Could not save the default provider: " + err.Error() + "\n")
		}
	}
	if err := t.Agent.Session.TrackLive(id); err != nil {
		t.print(err.Error() + "\n")
	}
	t.print("Provider: " + next.Protocol + " · Model: " + id + "\n")
	if vercel != nil && vercel.PassNotice != "" {
		if t.raw {
			t.printRendered(vercel.TerminalPassNotice() + "\n")
		} else {
			t.print(vercel.PassNotice + "\n")
		}
	}
	return nil
}

// Provider requests may read these launch defaults while the composer changes speed.
// The session already synchronizes its own saved preferences.
type speedDefaults struct {
	fast, ultra *bool
	fallback    bool
}

func (t *Terminal) publishSpeedDefaults() {
	t.requestSpeed.Store(&speedDefaults{t.FastOverride, t.UltrafastOverride, t.fastDefault})
}

func (t *Terminal) bindRequestSpeed(client *provider.Client, owner *session.Session) {
	t.publishSpeedDefaults()
	client.FastMode = func() bool {
		defaults := t.requestSpeed.Load()
		return owner.FastMode(defaults.fast, defaults.fallback)
	}
	client.UltrafastMode = func() bool { return owner.UltrafastMode(t.requestSpeed.Load().ultra) }
}

func (t *Terminal) launchDirectory() string {
	if t.Agent != nil && t.Agent.Workspace != nil && t.Agent.Workspace.LaunchDirectory != "" {
		return t.Agent.Workspace.LaunchDirectory
	}
	return t.Repo
}

func (t *Terminal) ultrafastMode() bool { return t.Agent.Session.UltrafastMode(t.UltrafastOverride) }

func (t *Terminal) changeSpeed(key string, current, enabled bool, apply func() error) error {
	modelID := t.Model
	owner, _ := t.Agent.Provider.(*provider.Client)
	return t.changeSetting("settings", key, onOff(current), onOff(enabled), "setting", func() error {
		client, _ := t.Agent.Provider.(*provider.Client)
		if t.Model != modelID || client != owner {
			return errors.New("The model changed while checking this setting. Select the speed again.")
		}
		return apply()
	})
}

func (t *Terminal) setUltrafast(enabled, fromSettings bool) error {
	return t.changeSpeed("ultrafast_mode", t.ultrafastMode(), enabled, func() error {
		if err := t.Agent.Session.SetUltrafast(enabled); err != nil {
			return err
		}
		err := t.saveUltrafastDefault(enabled, fromSettings)
		if err == nil {
			t.playSound("click")
		}
		return err
	})
}

func (t *Terminal) temporaryModel(id string) bool {
	return id != "" && id == t.launchModel && !t.LaunchDefaults.ModelFromProfile
}

func (t *Terminal) saveUltrafastDefault(enabled, fromSettings bool) error {
	defer t.publishSpeedDefaults()
	t.UltrafastOverride = nil
	if enabled {
		t.FastOverride = nil
	}
	if fromSettings || t.Model != "" && !t.temporaryModel(t.Model) {
		if err := profile.SetUltrafastDefault(t.Storage, t.launchDirectory(), enabled); err != nil {
			return err
		}
	}
	if enabled && t.fastDefault {
		t.saveFastDefault(false, fromSettings)
	}
	t.print("Ultrafast mode: requested " + onOff(enabled) + "\n")
	return nil
}

func (t *Terminal) setFast(enabled, fromSettings, tokenPass bool) error {
	current := !t.ultrafastMode() && t.Agent.Session.FastMode(t.FastOverride, t.fastDefault)
	return t.changeSpeed("fast_mode", current, enabled, func() error {
		if err := t.Agent.Session.SetFast(enabled, t.fastBinding()); err != nil {
			return err
		}
		if enabled {
			t.UltrafastOverride = nil
		}
		t.saveFastDefault(enabled, fromSettings)
		t.playSound("click")
		if !fromSettings {
			t.print("Fast mode: " + onOff(enabled) + "\n")
			if enabled && tokenPass {
				t.print("Fast mode bills AI Gateway credits. Run /fast off to use Token Pass credit.\n")
			}
		}
		return nil
	})
}

func (t *Terminal) saveFastDefault(enabled, includeLaunch bool) {
	defer t.publishSpeedDefaults()
	t.FastOverride = nil
	if t.Model != "" && (includeLaunch || !t.temporaryModel(t.Model)) {
		client, ok := t.Agent.Provider.(*provider.Client)
		if !ok {
			return
		}
		if err := profile.SaveModelSelection(t.Storage, client.ConnectionID(), t.Model, "", &enabled); err != nil {
			t.print("Could not save the fast mode default: " + err.Error() + "\n")
			return
		}
		t.applySavedFast(enabled)
	}
}

func (t *Terminal) applySavedFast(enabled bool) {
	if enabled {
		t.UltrafastOverride = nil
		if previous, err := profile.UltrafastDefault(t.Storage, t.launchDirectory()); err == nil && previous {
			if err := profile.SetUltrafastDefault(t.Storage, t.launchDirectory(), false); err != nil {
				t.print(err.Error() + "\n")
			}
		}
	}
	t.fastDefault = enabled
	t.defaultBinding = t.fastBinding()
}

func isSpeedCommand(command string) bool {
	name, _, _ := strings.Cut(command, " ")
	return name == "/fast" || name == "/ultrafast"
}

// speedCommand returns the catalog lookup to perform if availability is unknown.
func (t *Terminal) speedCommand(command string, client *provider.Client, catalog []provider.CatalogModel, loaded bool) string {
	fields := strings.Fields(command)
	arg := strings.ToLower(strings.Join(fields[1:], " "))
	var caps *provider.Capabilities
	if entry := inlineModel(catalog, t.Model); loaded && entry != nil {
		caps = entry.Capabilities
	}
	if fields[0] == "/ultrafast" {
		switch arg {
		case "off":
			if err := t.setUltrafast(false, false); err != nil {
				t.print(err.Error() + "\n")
			}
			return ""
		case "", "status", "on":
			if arg == "" {
				arg = "status"
			}
			route := client != nil && client.Protocol == "gateway" && strings.HasPrefix(t.Model, "openai/")
			if t.ultrafastMode() {
				if arg == "status" {
					t.print("Ultrafast mode: requested: on\n")
					return ""
				}
				// An existing request survives a missing route or a catalog
				// that has not arrived. Acknowledging it changes no settings.
				if !route || caps == nil || !caps.Ultrafast {
					t.print("Ultrafast mode: requested on\n")
					return ""
				}
			}
			if !route {
				t.print("This model does not come with an Ultrafast mode.\n")
				return ""
			}
			command = "/ultrafast " + arg
		default:
			t.print("usage: /ultrafast [on|off|status]\n")
			return ""
		}
	} else {
		switch {
		case arg != "" && arg != "on" && arg != "off":
			t.print("usage: /fast [on|off]\n")
			return ""
		case arg == "off" || arg == "" && !t.ultrafastMode() && t.Agent.Session.FastMode(t.FastOverride, t.fastDefault):
			if err := t.setFast(false, false, false); err != nil {
				t.print(err.Error() + "\n")
			}
			return ""
		case client == nil || client.Protocol != "codex" && client.Protocol != "gateway" && client.Protocol != "grok":
			t.print("This model does not come with a fast mode.\n")
			return ""
		}
		command = "/fast on"
	}
	if !loaded {
		return command
	}
	switch command {
	case "/ultrafast status":
		if caps != nil && !caps.Ultrafast {
			t.print("This model does not come with an Ultrafast mode.\n")
		} else {
			t.print("Ultrafast mode: requested: off\n")
		}
	case "/ultrafast on":
		switch {
		case caps == nil:
			t.print("gx cannot confirm that this model has an Ultrafast mode, so Ultrafast stays off.\n")
		case !caps.Ultrafast:
			t.print("This model does not come with an Ultrafast mode.\n")
		default:
			if err := t.setUltrafast(true, false); err != nil {
				t.print(err.Error() + "\n")
			}
		}
	case "/fast on":
		switch {
		case caps == nil:
			t.print("gx cannot confirm that this model has a fast mode, so fast mode stays off.\n")
		case caps.Fast:
			if err := t.setFast(true, false, caps.TokenPass); err != nil {
				t.print(err.Error() + "\n")
			}
		default:
			t.print("This model does not come with a fast mode.\n")
		}
	}
	return ""
}

func (t *Terminal) showEffort(choice string) {
	if choice != "" {
		if err := t.changeEffort(choice, true); err != nil {
			t.print(err.Error() + "\n")
		}
		return
	}
	level := t.Agent.Session.ReasoningEffort()
	if level == "" || level == "auto" {
		level = "default"
	}
	t.print("Reasoning effort: " + level + "\n")
}

func (t *Terminal) changeEffort(choice string, announce bool) error {
	level, err := model.ParseEffort(choice)
	if err != nil {
		return err
	}
	old := t.Agent.Session.ReasoningEffort()
	if old == "" {
		old = "auto"
	}
	return t.changeSetting("effort", "effort", old, level, "setting", func() error {
		if err := t.Agent.Session.SetEffort(level); err != nil {
			return err
		}
		_, err := profile.SetEffort(t.Storage, level)
		if announce {
			t.showEffort("")
			t.playSound("click")
		}
		return err
	})
}

// Session commands write previews before committing and share the terminal's output lock.
type modOutput struct{ t *Terminal }

func (w modOutput) Write(p []byte) (int, error) { w.t.print(string(p)); return len(p), nil }
func (t *Terminal) runMods(ctx context.Context, line string) error {
	args, err := commandArgs(line)
	if err != nil {
		return err
	}
	return t.ModCommand(ctx, t.Storage, args[1:], modOutput{t})
}

func (t *Terminal) imageCommand(line string, images *[]model.Image) string {
	line = strings.TrimSpace(line)
	fields := strings.Fields(line)
	if fields[0] != "/images" {
		path := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
		if path == "" {
			return "usage: /image <path>"
		}
		img, err := attachment.LoadImage(t.launchDirectory(), path)
		if err != nil {
			return clean(attachment.ImageNotice(err))
		}
		*images = append(*images, img)
		return "attached image: " + clean(img.Name)
	}
	switch {
	case len(fields) == 2 && fields[1] == "clear":
		*images = nil
		return "cleared pending images"
	case len(*images) == 0:
		return "no pending images"
	}
	lines := []string{fmt.Sprintf("%d pending", len(*images))}
	for _, img := range *images {
		lines = append(lines, " - "+clean(img.Name)+" ("+img.MediaType+")")
	}
	return strings.Join(lines, "\n")
}

func undoNotice(ctx context.Context, a *agent.Agent) string {
	target, edit, ok := a.Session.PopUndo()
	if !ok {
		return "Nothing to undo."
	}
	if err := a.Workspace.UndoEdit(ctx, target, edit); err != nil {
		return clean(fmt.Sprintf("Could not undo %s: %v", target, err))
	}
	if edit.Created {
		return "Deleted " + clean(target) + " (was newly created)"
	}
	return "Restored " + clean(target)
}

func renameNotice(s *session.Session, line string) string {
	title, unchanged, err := s.Rename(strings.TrimPrefix(strings.TrimSpace(line), "/rename"))
	if err != nil {
		return clean(err.Error())
	}
	if unchanged {
		return fmt.Sprintf("already named %q", title)
	}
	return fmt.Sprintf("renamed to %q", title)
}

func (t *Terminal) command(line string) (quit, handled bool) {
	fields := strings.Fields(line)
	switch line {
	case "/quit", "/exit":
		return true, true
	case "/feedback":
		const url = "https://github.com/skanga/gx/issues/new"
		if openExternalURL(context.Background(), url) {
			t.print("Opened " + url + ".\n")
		} else {
			t.print("Could not open " + url + ". Open it manually.\n")
		}
		return false, true
	case "/stats":
		t.showRenderStats()
		return false, true
	case "/version":
		t.print("gx " + cmp.Or(t.Version, terminalBuild()) + "\n")
		return false, true
	case "/help":
		if t.ModCommand != nil {
			t.print(help)
		} else {
			t.print(strings.Replace(help, modHelp, "", 1))
		}
		return false, true
	}
	if fields[0] == "/mods" && t.ModCommand != nil {
		if err := t.runMods(context.Background(), line); err != nil {
			t.print(err.Error() + "\n")
		}
		return false, true
	}
	switch fields[0] {
	case "/sound":
		level := onOff(!t.sound.TurnEnd)
		if len(fields) == 2 {
			level = fields[1]
		}
		if len(fields) > 2 || !slices.Contains(soundLevels, level) {
			t.print("usage: /sound [on|off|max]\n")
		} else if err := t.setSound(level); err != nil {
			t.print(err.Error() + "\n")
		}
	case "/theme":
		t.themeCommand(fields[1:])
	case "/shell":
		if len(fields) != 2 || fields[1] != "reload" {
			t.print("usage: /shell reload\n")
			break
		}
		workspace.ReloadShellStartup()
		t.print("The next command reloads your shell startup files. Remembered command approvals were reset.\n")
	case "/workspace":
		t.workspaceCommand(strings.TrimSpace(strings.TrimPrefix(line, "/workspace")), false)
	case "/hook", "/hooks":
		var output strings.Builder
		args, err := commandArgs(line)
		if err == nil && t.HookCommand != nil {
			err = t.HookCommand(context.Background(), t.Storage, args[1:], &output)
		}
		if err != nil && output.Len() == 0 {
			fmt.Fprintln(&output, err)
		}
		t.print(output.String())
	case "/mcp":
		var output strings.Builder
		cwd, err := os.Getwd()
		if err == nil {
			var args []string
			args, err = commandArgs(line)
			if err == nil {
				err = t.Agent.MCP.ShellCommand(context.Background(), t.Agent.Profile, cwd, args[1:], &output, &output)
			}
		}
		if err != nil {
			fmt.Fprintln(&output, err)
		}
		t.print(output.String())
	case "/skills":
		t.skillCommand(context.Background(), strings.TrimSpace(strings.TrimPrefix(line, "/skills")))
	case "/image", "/img", "/images":
		t.print(t.imageCommand(line, &t.images) + "\n")
	case "/copy":
		t.copyReply(strings.TrimSpace(strings.TrimPrefix(line, "/copy")), t.Agent.Session.CopyReplies())
	case "/diff":
		t.printRendered(paintPatch(t.Agent.Session.Diff(), t.currentPalette(t.colorEnabled())) + "\n")
	case "/rename":
		t.print(renameNotice(t.Agent.Session, line) + "\n")
	case "/new", "/clear", "/reset":
		if len(fields) != 1 {
			t.print("usage: " + fields[0] + "\n")
			break
		}
		next, storeErr := session.OpenConversation(t.Storage, t.launchDirectory())
		err := next.SetAgentProfile(t.Agent.Session.AgentProfile())
		if c, ok := t.Agent.Provider.(*provider.Client); ok && err == nil {
			if id := c.SavedModel(t.Agent.Session); id != "" || c.Connection != nil || t.launchModel != "" {
				err = next.SetModel(c.SessionConnectionID(), id)
			}
		}
		if err == nil {
			fast, binding := t.fastDefault, t.defaultBinding
			if saved, bound := t.Agent.Session.FastPreference(); saved != nil {
				fast, binding = *saved, bound
			}
			err = next.InitializeSpeed(fast, binding, t.Agent.Session.UltrafastMode(nil))
		}
		effort := t.Agent.Session.SavedEffort()
		if effort == "" {
			effort = t.Agent.Workspace.DefaultEffort
		}
		if err == nil && effort != "" {
			err = next.SetEffort(effort)
		}
		if err == nil {
			err = t.activateSession(next, t.Model)
		} else {
			next.Close()
		}
		if err != nil {
			t.print(err.Error() + "\n")
			break
		}
		if t.raw {
			fmt.Fprint(t.Out, "\x1b[2J\x1b[H")
			t.banner()
		}
		t.print("Started a new session.\n")
		if storeErr != nil {
			t.print("This conversation will not be saved: " + storeErr.Error() + "\n")
		}
	case "/resume":
		if len(fields) > 2 {
			t.print("Unknown command. Try /help.\n")
			break
		}
		id := ""
		if len(fields) > 1 {
			id = fields[1]
		}
		if err := t.resume(id); err != nil {
			t.print(err.Error() + "\n")
		}
	case "/effort":
		if len(fields) > 2 {
			t.print("usage: /effort [level]\n")
			break
		}
		level := ""
		if len(fields) == 2 {
			level = fields[1]
		}
		t.showEffort(level)
	case "/allowlist":
		_, args := nextWord(line)
		if err := t.allowlist(args); err != nil {
			t.print(err.Error() + "\n")
		}
	case "/permissions":
		if len(fields) == 1 {
			t.print("Permission mode: " + t.Agent.PermissionMode() + "\n")
			if err := t.printRules(); err != nil {
				t.print(err.Error() + "\n")
			}
			grants := t.Agent.SessionGrants()
			if len(grants) == 0 {
				t.print("Session grants: (none)\n")
			} else {
				t.print("Session grants:\n")
				for _, g := range grants {
					t.print("  " + g.String() + "\n")
				}
			}
			rules := t.Agent.Session.SavedPermissionRules()
			t.print(fmt.Sprintf("Saved rules: %d\n", len(rules)))
			for _, rule := range rules {
				t.print(fmt.Sprintf("  %d %s %s\n", rule.ID, rule.Decision, gateway.SafeLine(rule.Identity)))
			}
			break
		}
		selected := strings.ToLower(fields[1])
		switch selected {
		case "reset":
			selected = "ask"
		case "yolo":
			selected = "full-access"
		}
		if len(fields) != 2 || !profile.ValidMode(selected) {
			t.print(permissionUsage + "\n")
			break
		}
		if err := t.changePermissionMode(selected, permissionChange{save: true, reset: strings.EqualFold(fields[1], "reset"), announce: true}); err != nil {
			t.print(err.Error() + "\n")
		}
	case "/mode":
		if len(fields) > 1 {
			switch fields[1] {
			case "ask", "auto", "full-access":
				if err := t.changePermissionMode(fields[1], permissionChange{announce: true}); err != nil {
					t.print(err.Error() + "\n")
				}
				return false, true
			default:
				t.print("Choose auto, ask or full-access.\n")
			}
		}
		t.print("Permission mode: " + t.Agent.PermissionMode() + "\n")
	default:
		if t.Agent.Workspace.SlashSkill(line) {
			return false, false
		}
		if line == "/setup" {
			t.print("/setup was removed; use /provider\n")
		} else {
			t.print("Unknown command. Try /help.\n")
		}
	}
	return false, true
}

func (t *Terminal) Run(in io.Reader, resumed bool) (runErr error) {
	var watcherTick <-chan time.Time
	var watcherGap time.Duration
	if t.Agent.Workspace != nil {
		enabled, err := profile.ExperimentalEnabled(t.Storage, t.Agent.Workspace.LaunchDirectory, profile.MonitorSetting)
		if err == nil && enabled {
			t.Agent.Workspace.Monitors = workspace.NewMonitors(t.Storage, t.Agent.Session.ID())
			watcherGap = commandmonitor.DeliveryGap()
			timer := time.NewTicker(min(time.Second, watcherGap))
			defer timer.Stop()
			watcherTick = timer.C
		}
	}
	t.Agent.MCP = &mcp.Runtime{Completions: &t.mcpStatuses, AgentServers: t.Agent.Session.AgentProfile().Servers}
	defer func() { t.Agent.MCP.Close(); t.Agent.MCP = nil }()
	t.questions = make(chan question)
	t.Agent.Print = t.print
	t.Agent.PrintToolResult = t.printToolResult
	t.Agent.Confirm = t.confirm
	t.Agent.ContinueAfterFailure = t.askRequestRecovery
	t.Agent.PickChildModel = t.pickChildModel
	type observedSwitch struct {
		child              *agent.Agent
		oldModel, newModel string
	}
	switches := make(chan observedSwitch)
	var pendingSwitches []observedSwitch
	t.Agent.ObserveChildSwitch = func(ctx context.Context, child *agent.Agent, oldModel, newModel string) {
		select {
		case switches <- observedSwitch{child, oldModel, newModel}:
		case <-ctx.Done():
		}
	}
	t.Agent.AskQuestions = t.askQuestions
	t.Agent.ShowQuestionResult = t.showQuestionResult
	defer func() { runErr = errors.Join(runErr, t.Agent.Session.Close()) }()
	defer t.sessionHooks.Close()
	defer t.sessionHooks.End(t.Agent, "exit")
	defer t.settingCheck.stop()
	defer func() {
		if t.instance != nil && t.instance.removed.Load() {
			t.Agent.Workspace.CloseShellJobs()
		} else {
			t.Agent.Workspace.TerminateShellJobs()
		}
		if w := t.Agent.Workspace; w != nil && w.Monitors != nil {
			if t.instance != nil && t.instance.host.relaunching.Load() {
				if err := w.Monitors.SaveRecord(); err != nil {
					runErr = errors.Join(runErr, err)
				}
			}
			if err := w.Monitors.StopAll(context.Background()); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}
		if t.instance == nil || !t.instance.host.relaunching.Load() {
			_ = commandmonitor.NewLogDirectory(t.Storage, t.Agent.Session.ID()).Remove()
		}
	}()
	if client, ok := t.Agent.Provider.(*provider.Client); ok {
		var err error
		dir := t.launchDirectory()
		t.fastDefault, t.defaultBinding, err = profile.FastDefault(t.Storage, dir, client.ConnectionID())
		if err != nil {
			return err
		}
		ultraDefault, err := profile.UltrafastDefault(t.Storage, dir)
		if err != nil {
			return err
		}
		if err := t.Agent.Session.InitializeSpeed(t.fastDefault, t.defaultBinding, ultraDefault); err != nil {
			return err
		}
		t.bindRequestSpeed(client, t.Agent.Session)
	}
	if t.LaunchDefaults.ModelOverride {
		t.launchModel = t.Model
	}
	if c, ok := t.Agent.Provider.(*provider.Client); ok {
		var err error
		t.profileModel, err = profile.WorkspaceModel(t.Storage, t.launchDirectory(), c.ConnectionID())
		if err != nil {
			return err
		}
		if t.Model == "" {
			t.Model = t.profileModel
			c.SelectModel(t.Model)
		}
	}
	if c, ok := t.Agent.Provider.(*provider.Client); ok && resumed {
		t.Model = t.resumedModel(t.Agent.Session)
		c.SelectModel(t.Model)
	}
	if c, ok := t.Agent.Provider.(*provider.Client); ok {
		if missing := c.MissingModel(t.Storage, t.Model); missing != nil {
			return missing
		}
		if t.Model == "" && (c.Protocol == "copilot" || c.Protocol == "anthropic") && c.Connection == nil {
			t.Model = "auto"
			c.SelectModel(t.Model)
		}
		if t.Model == "" && c.Protocol == "google" && c.Connection == nil {
			t.Model = provider.GoogleDefaultModel
			c.SelectModel(t.Model)
		}
		var speed *bool
		if c.Protocol == "gateway" {
			var paid bool
			if t.Model == "" && (resumed || t.PickSession) {
				t.Model = provider.GatewayDefaultModel
			}
			lookupCtx, stopLookup := context.WithCancel(context.Background())
			defer func() { stopLookup(); c.WaitGatewayCheck() }()
			t.Model, paid = c.GatewayStartModel(lookupCtx, t.Storage, t.Model, true)
			c.SelectModel(t.Model)
			if paid && t.FastOverride == nil {
				standard := false
				speed = &standard
			}
		}
		savedModel := t.durableStartupModel(c)
		if c.Connection != nil || savedModel != "" || t.launchModel != "" {
			if err := t.Agent.Session.SetModelOptions(c.SessionConnectionID(), savedModel, "", speed, ""); err != nil {
				return err
			}
		}
	}
	t.overrideModel = t.Model
	if (!resumed || t.PickSession) && t.Agent.Session.SavedEffort() == "" && t.Agent.Workspace.DefaultEffort != "" {
		if err := t.Agent.Session.SetEffort(t.Agent.Workspace.DefaultEffort); err != nil {
			return err
		}
	}
	t.Agent.Session.SetLaunchEffort(t.LaunchDefaults.Effort)
	if err := t.Agent.Session.TrackLive(t.Model); err != nil {
		return err
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, watchedSignals...)
	defer signal.Stop(signals)
	inputFile, inputOK := in.(*os.File)
	outputFile, outputOK := t.Out.(*os.File)
	if t.instance == nil {
		original := t.Out
		t.Out = renderWriter{original, &t.counters}
		defer func() { t.Out = original }()
	}
	if t.instance != nil {
		outputFile = t.instance.host.file
		outputOK = outputFile != nil
	}
	interactiveTTY := t.Host != nil || inputOK && outputOK && term.IsTerminal(inputFile.Fd()) && term.IsTerminal(outputFile.Fd())
	if interactiveTTY && t.Host == nil {
		t.fd = outputFile.Fd()
	}
	if interactiveTTY {
		t.Agent.MCP.Notice = func(s string) { t.print(s + "\n") }
		t.Agent.MCP.Confirm = formPresenter{selectAnswer: t.selectFormAnswer, urlNotice: t.print}.confirmMCP
	}
	var cooked *term.State
	if t.Host != nil {
		t.raw = true
		t.display.width, t.display.height = t.Host.Size()
		fmt.Fprint(t.Out, enableInputModes(true))
		defer fmt.Fprint(t.Out, disableInputModes())
	} else if t.instance != nil && t.instance.host.raw {
		cooked = t.instance.host.cooked
		t.raw, t.fd = true, outputFile.Fd()
		t.display.width, t.display.height, _ = t.size()
	} else if runtime.GOOS != "windows" && interactiveTTY {
		state, err := term.MakeRaw(inputFile.Fd())
		if err != nil {
			return err
		}
		cooked = state
		t.raw, t.fd = true, outputFile.Fd()
		t.display.width, t.display.height, _ = t.size()
		fmt.Fprint(t.Out, enableInputModes(true))
		defer func() {
			fmt.Fprint(t.Out, disableInputModes())
			runErr = errors.Join(runErr, term.Restore(inputFile.Fd(), cooked))
		}()
	}
	if t.raw {
		t.frameTrace = debugtrace.Open(t.Storage, nil)
		defer t.frameTrace.Close()
		dst := t.Out
		t.resumeWrites = &resumeOutput{out: dst}
		t.Out = t.resumeWrites
		defer func() {
			runErr = errors.Join(runErr, t.resumeWrites.finish())
			t.Out, t.resumeWrites = dst, nil
		}()
	}
	t.sound, runErr = profile.SoundPreferences(t.Storage, t.launchDirectory())
	if runErr != nil {
		t.print("Sound settings: " + runErr.Error() + "\n")
	}
	t.playSound("bloom")
	t.messageBackground, runErr = profile.WorkspacePreferenceEnabled(t.Storage, t.launchDirectory(), profile.MessageBackground)
	if runErr != nil {
		t.print("Message background: " + runErr.Error() + "\n")
	}
	t.slashMenuCategories, runErr = profile.WorkspacePreferenceEnabled(t.Storage, t.launchDirectory(), profile.SlashMenuCategories)
	if runErr != nil {
		t.print("Slash menu categories: " + runErr.Error() + "\n")
	}
	t.collapseTools, runErr = profile.WorkspacePreferenceEnabled(t.Storage, t.launchDirectory(), profile.CollapseToolCalls)
	if runErr != nil {
		t.print("Collapse tool calls: " + runErr.Error() + "\n")
		runErr = nil
	}
	if t.resumeWrites != nil && t.Agent.NewShellOutput == nil {
		t.Agent.NewShellOutput = t.resumeWrites.newShellOutput
		defer func() { t.Agent.NewShellOutput = nil }()
	}
	t.Agent.GroupToolOutput = t.groupsTool
	reportShellNotice := func() {
		if notice := workspace.TakeShellStartupNotice(); notice != "" {
			t.print("[notice] " + notice + "\n")
		}
	}
	t.Agent.MCPProgress = func(_ string, text string) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.raw && !t.collapseTools {
			t.progress.phase = statusLine(text, 160)
			t.paintTurnProgressLocked()
		}
	}
	previousToolEvent := t.Agent.ToolEvent
	t.Agent.ToolEvent = func(c model.Call, target, status, result string, e *session.EditSummary) {
		reportShellNotice()
		if previousToolEvent != nil {
			previousToolEvent(c, target, status, result, e)
		}
		if t.groupsTool(c) {
			t.observeTool(c, target, status, result, e, true)
		}
	}
	stopInput := make(chan struct{})
	defer close(stopInput)
	events := make(chan inputEvent)
	var instanceStop, instanceRedraw, instanceRefresh, instanceNotice <-chan struct{}
	var idleProbe <-chan chan bool
	var instanceUpdate <-chan string
	var instanceClose <-chan instanceCloseRequest
	hostList := agentList{browsing: true}
	if t.instance != nil {
		idleProbe = t.instance.idleProbe
		instanceUpdate = t.instance.update
		instanceClose = t.instance.closeRequests
		instanceNotice = t.instance.notice
		instanceRefresh = t.instance.refresh
		events = t.instance.events
		instanceStop, instanceRedraw = t.instance.stop, t.instance.redraw
	} else {
		go readInput(in, t.raw, events, stopInput)
	}
	launchPrompt := t.InitialPrompt
	initialEvent := make(chan inputEvent, 2)
	var monitor themeMonitor
	defer func() {
		if !monitor.rearm.IsZero() {
			_ = t.writeControl(disableThemeReports)
		}
	}()
	if t.colorEnabled() && profile.ThemeFollowsBackground(t.Storage) {
		t.terminalBG = detectBackground(t.Out, events, &initialEvent)
		if t.terminalBG != nil {
			t.backgroundLight = &t.terminalBG.light
		}
	}
	var themeNotice string
	var themeTick <-chan time.Time
	if interactiveTTY {
		t.themes = liveThemeCatalog{options: profile.BuiltinThemes()}
		t.themes.request(t.Storage)
		defer t.themes.close()
		t.themeSettings.Watch(filepath.Join(t.Storage, profile.SettingsFile))
		timer := time.NewTicker(2 * time.Second)
		defer timer.Stop()
		themeTick = timer.C
		name, source := profile.RequestTheme(t.Storage, "")
		t.themeName = name
		palette, shown, notice := profile.ReadThemePalette(t.Storage, name, source, t.colorEnabled(), t.backgroundLight, &t.themeFiles, "")
		themeNotice = notice
		t.themeShown = shown
		t.themePalette = &palette
		t.markdownOutput = outputFile
		stream := t.newReplyStream()
		t.assistantStream = stream
		t.Agent.AssistantText, t.Agent.AssistantTextDone = stream.push, stream.finish
		t.Agent.DiscardAssistantText = stream.discard
	}
	var shortcuts profile.ShortcutBindings
	if t.raw {
		shortcuts.Reload(t.Storage, true)
	}
	t.banner()
	if t.instance != nil {
		if tape := t.instance.host.tape; tape != nil && !tape.silent {
			t.print(tape.notice + "\n")
		}
	}
	hiddenIssues := 0
	for _, issue := range t.ConfigWarnings {
		if strings.HasPrefix(issue, "warning: ") {
			t.print(issue + "\n")
		} else {
			hiddenIssues++
		}
	}
	if count := hiddenIssues; count != 0 {
		noun := "configuration issue"
		if count != 1 {
			noun += "s"
		}
		t.print(fmt.Sprintf("config: %d %s (ctrl+o to view)\n", count, noun))
	}
	if themeNotice != "" {
		t.print(gateway.SafeLine(themeNotice) + "\n")
	}
	if resumed {
		if !t.upgradeRelaunch {
			t.showSessionNotice("resumed")
		}
		t.transcript()
	}
	var input composer
	input.mods = t.ModCommand != nil
	input.loadSkills = t.Agent.Workspace.SkillCatalog
	input.launchOptions = t.launchOptions
	input.themeOptions = t.themeOptions
	input.copyReplies = func() (string, []string) {
		s := t.Agent.Session
		return s.ID(), s.CopyReplies()
	}
	input.loadServers = func() []mcp.ServerCompletion {
		cwd, err := os.Getwd()
		if err != nil {
			return nil
		}
		return t.mcpStatuses.Servers(t.Agent.Profile, cwd, t.Agent.Session.AgentProfile().Servers)
	}
	files := newFileCompletions(stopInput, t.raw)
	defer files.close()
	fileDraft := &input
	refreshFiles := func() { files.update(&input, t.Agent.Workspace) }
	var err error
	t.statusItems, err = profile.StatusLine(t.Storage, t.launchDirectory())
	if err != nil {
		t.print("Status line: " + err.Error() + "\n")
	}
	t.refreshWorkspaceLabel()
	t.refreshContextLabel()
	t.sessionTitles, err = profile.WorkspacePreferenceEnabled(t.Storage, t.launchDirectory(), profile.SessionTitles)
	if err != nil {
		t.print("Session title generation disabled: " + err.Error() + "\n")
		t.sessionTitles = false
	}
	t.rexSessionRename, err = profile.WorkspacePreferenceEnabled(t.Storage, t.launchDirectory(), profile.RexSessionRename)
	if err != nil {
		t.print("Rex session naming disabled: " + err.Error() + "\n")
		t.rexSessionRename = false
	}
	historyEnabled, err := profile.PromptHistoryEnabled(t.Storage, t.launchDirectory())
	if err != nil {
		t.print("Prompt history disabled: " + err.Error() + "\n")
	}
	historyLoaded := false
	var waiting *question
	var savedDraft composer
	childDrafts := map[string]*composer{}
	// Keep the current history available even while a question owns input.
	var recall composer
	recordHistory := func(c *composer, line string) {
		dropped := c.remember(line)
		recall.followHistory(c, dropped)
		main := &input
		if waiting != nil {
			main = &savedDraft
		}
		if main != c {
			main.followHistory(c, dropped)
		}
		for _, child := range childDrafts {
			if child != c {
				child.followHistory(c, dropped)
			}
		}
	}
	loadHistory := func() {
		rows, err := profile.RecentPrompts(t.Storage, t.launchDirectory())
		if err != nil {
			t.print("Could not load prompt history: " + err.Error() + "\n")
		} else {
			historyLoaded = true
			for _, row := range rows {
				recordHistory(&input, row)
			}
		}
	}
	if historyEnabled {
		loadHistory()
	}
	restoreDraft := func() (bool, error) {
		draft, err := t.Agent.Session.TakeRestoredDraft()
		if err != nil || draft == nil {
			return false, err
		}
		for _, m := range draft.Prompts {
			input.appendRecoveredPrompt(m)
		}
		if n := len(draft.Prompts); n > 0 {
			t.print("Restored " + recapCount(n, "undelivered prompt", "undelivered prompts") + " to the composer. Press Enter to send.\n")
			if !t.raw {
				t.print("Draft (Enter sends, or type a replacement): " + input.expandedDraft() + "\n")
			}
		}
		if draft.Unreadable > 0 {
			t.print(recapCount(draft.Unreadable, "prompt", "prompts") + " could not be restored.\n")
		}
		if draft.MissingImages > 0 {
			t.print(recapCount(draft.MissingImages, "image", "images") + " could not be restored.\n")
		}
		return len(draft.Prompts) > 0, nil
	}
	if _, err := restoreDraft(); err != nil {
		return err
	}
	draftSession := t.Agent.Session
	attachClipboardImage := func(img *model.Image) {
		if input.insertImage(img) {
			t.print("attached image: " + img.Name + "\n")
		}
	}
	rememberInput := func(c *composer, line string) {
		if historyEnabled {
			recordHistory(c, line)
			if err := profile.RememberPrompt(t.Storage, t.launchDirectory(), line); err != nil {
				t.print("Could not save prompt history: " + err.Error() + "\n")
			}
		} else {
			c.clear()
		}
	}
	prefix := "gx> "
	var workspacePicker *workspaceMenu
	var picker *sessionPicker
	resumeCatalog := resumeCatalogLoader{async: t.raw}
	defer resumeCatalog.cancelUnlessCurrent(nil)
	var opening resumeOpen
	defer opening.stop()
	client, _ := t.Agent.Provider.(*provider.Client)
	if t.PickSession {
		picker = t.openResumePicker(false, &resumeCatalog)
	} else {
		picker = t.credentialPicker(client)
	}
	startupPicker := picker
	waitingStartup := t.PickSession && t.instance != nil
	launchProfile := t.Agent.Session.AgentProfile()
	t.traceProfile(launchProfile)
	pendingProfile := t.PickProfile && picker != nil
	if picker != nil {
		prefix = picker.prefix()
		t.drawPicker(picker, prefix)
	} else {
		// Paint the first frame before reading the saved-session catalog.
		if t.raw {
			t.draw(prefix, &input)
		}
		hint := t.checkInterrupted && session.HasInterruptedTurn(t.Storage, t.launchDirectory())
		if hint {
			t.hide()
			t.print("Interrupted turn · /resume to continue\n")
		}
		if !t.raw || hint {
			t.draw(prefix, &input)
		}
	}
	var resizeSettle <-chan time.Time
	resizeWidth, resizeHeight := t.display.width, t.display.height
	resetDue := false
	observeResize := func() {
		if !t.raw {
			return
		}
		w, h, err := t.size()
		if err == nil && w > 0 && h > 1 && (w != resizeWidth || h != resizeHeight) {
			resizeWidth, resizeHeight = w, h
			resetDue = false
			resizeSettle = time.After(100 * time.Millisecond)
		}
	}
	var hostResize <-chan struct{}
	if t.Host != nil {
		hostResize = t.Host.Resized
		t.Host.Ready()
	}
	var catalog []provider.CatalogModel
	var catalogLoaded time.Time
	catalogCommand := ""
	var catalogResult *[]provider.CatalogModel
	var preset map[string]any
	supportsCatalogEffort := func() bool {
		return client != nil && (client.Protocol == "codex" || client.Protocol == "gateway" || client.Protocol == "grok" || (client.Protocol == "copilot" || client.Protocol == "anthropic") || client.Connection != nil)
	}
	if client != nil {
		input.modelOptions = func() ([]provider.CatalogModel, string, string) {
			return catalog, t.Model, t.Agent.Session.ReasoningEffort()
		}
	}
	input.effortOptions = func() ([]string, string) {
		if !supportsCatalogEffort() {
			return nil, ""
		}
		return t.effortLevels(catalog), t.Agent.Session.ReasoningEffort()
	}
	offeredProviders := profile.OfferedProviders(t.Storage, t.providerNames())
	if t.NewProvider != nil && client != nil {
		input.providerOptions = func() ([]string, string) { return offeredProviders, client.Protocol }
		input.providerSources = make(map[string]string)
		for _, name := range offeredProviders {
			target := t.NewProvider(name)
			if target == nil {
				continue
			}
			if connection := target.Connection; connection != nil {
				source := "settings"
				if connection.ModName != "" {
					source = "mod " + gateway.SafeLine(connection.ModName)
				}
				input.providerSources[name] = source
			} else {
				switch name {
				case "gateway":
					input.gatewayMethods = true
				case "google":
					input.googleMethods = true
				}
			}
		}
	}
	var done chan error
	var feedbackExpiry <-chan time.Time
	var creditsReply <-chan string
	var manualCompaction, hookRunning bool
	var childOperationID, childOperationNotice string
	var undoResult string
	var workingTurn, interruptingRetry bool
	var submittedPrompt model.Message
	var progressTick <-chan time.Time
	var progressTimer *time.Ticker
	if t.raw {
		if !t.collapseTools {
			t.Agent.ToolPreview = t.previewTool
			previous := t.Agent.UnexecutedTool
			t.Agent.UnexecutedTool = func(id, name, reason string) {
				if previous != nil {
					previous(id, name, reason)
				}
				// Recovery settles before the request's deferred Markdown flush.
				if t.assistantStream != nil {
					t.assistantStream.finish()
				}
				t.print(statusLine(reason, 256) + "\n")
			}
			defer func() { t.Agent.UnexecutedTool = previous }()
		}
		t.Agent.TokenProgress = t.updateTurnProgress
		t.Agent.CompactionProgress = t.updateCompaction
		defer func() {
			t.Agent.ToolPreview = nil
			t.Agent.TokenProgress = nil
			t.Agent.CompactionProgress = nil
			if progressTimer != nil {
				progressTimer.Stop()
			}
		}()
	}
	turns, closeTurns := context.WithCancelCause(context.Background())
	revocationsDone := make(chan struct{})
	go func() {
		defer close(revocationsDone)
		_, _ = gateway.RetryVercelSignOuts(turns)
		_ = gateway.RetryGrokSignOuts(turns)
		_ = googleauth.RetryDisconnect(turns)
		mcp.RetrySignOuts(turns, t.Storage)
	}()
	defer func() {
		closeTurns(nil)
		<-revocationsDone
	}()
	var cancel context.CancelFunc
	var cancelTurn context.CancelCauseFunc
	var turnCtx context.Context
	var questionInterrupted bool
	startTurnContext := func() context.Context {
		ctx, stop := context.WithCancelCause(turns)
		turnCtx, cancelTurn = ctx, stop
		cancel = func() { stop(nil) }
		return ctx
	}
	cancelFromInput := func() {
		if cancelTurn != nil {
			if turnCtx.Err() == nil {
				t.playSound("press")
				t.acknowledgeToolInterrupt()
				// InterruptTurn clears the retry checkpoint before the turn returns.
				interruptingRetry = workingTurn && t.Agent.Session.RequestRetry().Attempt > 0
			}
			cancelTurn(agent.ErrUserInterrupt)
		} else if cancel != nil {
			cancel()
		}
	}
	statusOffset := -1
	var panelFields func() []statusField
	statusTitle := "Status"
	suspendedPanel := -1
	var helpMenu *commandHelp
	var browser *mcpMenu
	var inspecting *mcp.ServerCompletion
	var details *mcp.ServerDetails
	var nextBrowserRefresh time.Time
	startInspection := func(selected mcp.ServerCompletion) {
		browser.open = &selected
		browser.detail = nil
		browser.notice = ""
		browser.detailIndex = 0
		browser.toolFilter.clear()
		cwd, err := os.Getwd()
		if err != nil {
			browser.notice = err.Error()
			return
		}
		ctx, stop := context.WithCancel(turns)
		cancel = stop
		done = make(chan error, 1)
		inspecting = browser.open
		details = new(mcp.ServerDetails)
		go func(out *mcp.ServerDetails, result chan error, r *mcp.Runtime, storage string) {
			var err error
			*out, err = r.Inspect(ctx, storage, cwd, selected)
			result <- err
		}(details, done, t.Agent.MCP, t.Agent.Profile)
	}
	var settingsMenu *settingsPanel
	usage := usagePanel{index: 2}
	defer usage.close()
	drawStatus := func(offset int) int {
		if browser != nil {
			t.drawMCPMenu(browser)
			return 0
		}
		if settingsMenu != nil {
			t.drawSettings(settingsMenu, historyEnabled)
			return 0
		}
		if helpMenu != nil {
			t.drawHelp(helpMenu)
			return 0
		}
		if usage.open {
			t.drawUsage(&usage)
			return 0
		}
		return t.drawStatus(statusTitle, panelFields(), offset)
	}

	var directChildID string
	var modelCommandChild *session.LiveAgent
	var modelCommandNotice string
	var modelCommandDone chan childModelResult
	var cancelModelCommand context.CancelFunc
	modelAccess := make(chan func(bool))
	stopModelCommand := func() {
		if modelCommandDone != nil {
			cancelModelCommand()
			<-modelCommandDone
			modelCommandDone, modelCommandChild, cancelModelCommand = nil, nil, nil
			modelCommandNotice = ""
		}
	}
	defer stopModelCommand()
	startChildModelCommand := func(list *agentList, row session.LiveAgent, command, query string, preset map[string]any) {
		ctx, stop := context.WithCancel(turns)
		if preset != nil {
			ctx = context.WithValue(ctx, childPresetKey{}, preset)
		}
		modelCommandChild, cancelModelCommand = &row, stop
		modelCommandDone = make(chan childModelResult, 1)
		list.notice = "Loading models…"
		go func(result chan childModelResult) {
			result <- t.selectListedChildModel(ctx, row, command, query, modelAccess)
		}(modelCommandDone)
	}
	var initialMainTurns int
	var childFinished <-chan error
	var directErr error
	var pager *transcriptPager
	var pagerTimer *time.Ticker
	var pagerTick <-chan time.Time
	closePager := func() {
		if pager != nil && pager.agents != nil {
			pager.agents.closeUsage()
		}
		if pagerTimer != nil {
			pagerTimer.Stop()
			pagerTimer = nil
			pagerTick = nil
		}
		pager = nil
		t.closeTranscript()
	}
	var wireClipboard terminalClipboardRead
	defer wireClipboard.reset()
	var loginPaste *loginInput
	var keySetupDraft *composer
	var savingKey *hiddenKeyInput
	restoreKeyDraft := func() {
		if keySetupDraft != nil {
			input, keySetupDraft = *keySetupDraft, nil
		}
	}
	acceptLoginInput := func(ev inputEvent) {
		if k := loginPaste.key; k != nil {
			if !k.input(ev) {
				t.print("API key exceeds the 8192-byte limit.\n")
			} else if ev.pasted && len(k.draft) > 0 {
				t.print("Key pasted. Press Enter to save.\n")
			}
			if k.submitted {
				// The worker owns the key bytes now. Resume editing the
				// original draft while validation and storage finish.
				savingKey, loginPaste = k, nil
				t.savingCredential = true
				restoreKeyDraft()
				prefix = "gx> "
				t.hide()
				t.draw(prefix, &input)
			} else if t.raw {
				input.set(strings.Repeat("•", min(len(k.draft), 32)))
				t.draw(prefix, &input)
			}
			return
		}
		loginPaste.input(ev)
		if ev.pasted && len(loginPaste.draft) > 0 && !loginPaste.tooLong {
			t.print("Callback pasted. Press Enter to submit.\n")
		}
	}
	var pendingQuestions []question
	// Changing a recovery choice can cross multiple worker/UI exchanges. Keep
	// that child's place until the request continues or its card returns.
	var recoveryOwner string
	var recoveryDone <-chan struct{}
	var guardRecoveryEnter bool
	var digitChoiceAt time.Time
	leaveAgentView := func() {
		childApproval := pager.agents.approval
		closePager()
		if childApproval != nil && waiting == childApproval {
			savedDraft = input
			input = composer{approval: waiting.approval}
			prefix = "Allow? [y/N] "
			if waiting.approval != nil && waiting.approval.command != nil {
				prefix = "Allow? "
			}
			if !waiting.approval.hasReview() {
				t.print(waiting.text + "\n")
			}
		}
		if waiting != nil && waiting.modelPicker != nil {
			t.drawPicker(waiting.modelPicker, waiting.modelPicker.prefix())
		} else if waiting != nil && waiting.batch != nil {
			t.drawQuestion(waiting.batch)
		} else {
			t.draw(prefix, &input)
		}
	}
	closeApprovalScreen := func() {
		if t.approvalScreenOpen {
			t.closeTranscript()
		}
	}
	dismissQuestion := func() {
		closeApprovalScreen()
		t.hide()
		input = savedDraft
		if picker != nil {
			prefix = picker.prefix()
		} else if loginPaste == nil {
			prefix = "gx> "
		}
		waiting = nil
	}
	defer func() {
		closePager()
		if cancel != nil {
			cancel()
			<-done
		}
		t.hide()
		if id := t.Agent.Session.SavedID(); t.instance == nil && runErr == nil && id != "" {
			t.print("Resume this session with:\ngx --resume " + id + "\n")
		}
	}()
	shortcutModel := false
	var recoveryPicker *question
	var beforeRecovery uint64
	interrupt := func() bool {
		workspacePicker = nil
		t.hide()
		if picker != nil && picker.label == welcomeLabel {
			picker, prefix = nil, "gx> "
			t.draw(prefix, &input)
			return false
		}
		if shortcutModel {
			shortcutModel = false
			picker = nil
			prefix = "gx> "
			if catalogCommand == "Ctrl-P" {
				catalogCommand = ""
				cancel()
			}
			t.draw(prefix, &input)
			return false
		}
		if picker != nil && workingTurn && (picker.label == "Resume" || picker.label == "Fork") {
			picker = nil
			prefix = "gx> "
			t.draw(prefix, &input)
			return false
		}
		if picker != nil {
			picker = nil
			launchPrompt = ""
			prefix = "gx> "
		}
		if waiting != nil {
			closeApprovalScreen()
			input = savedDraft
			prefix = "gx> "
			waiting = nil
		}
		if cancel != nil {
			stopping := t.raw && t.showCompactionStopping()
			cancelFromInput()
			return stopping
		} else {
			input.clear()
			t.print("^C\n")
			t.draw(prefix, &input)
		}
		return false
	}
	var exitTimer *time.Timer
	var exitExpired <-chan time.Time
	disarmExit := func() {
		if exitTimer != nil {
			exitTimer.Stop()
		}
		exitExpired = nil
		t.exitDeadline = time.Time{}
	}
	defer disarmExit()
	var escapeExpired <-chan time.Time
	var escapeDeadline time.Time
	disarmEscape := func() {
		t.escapeHint = ""
		escapeExpired = nil
	}
	confirmEscape := func(hint string, window time.Duration) bool {
		now := time.Now()
		if t.escapeHint == hint && !now.After(escapeDeadline) {
			disarmEscape()
			return true
		}
		t.escapeHint = hint
		escapeDeadline = now.Add(window)
		escapeExpired = time.After(window)
		return false
	}
	defer disarmEscape()
	cancelScheduledCompaction := func() bool {
		if done != nil || t.Agent.Session.SwapRequestedCompaction("") == "" {
			return false
		}
		t.hide()
		t.print("Compaction cancelled. Try /compact again when ready.\n")
		t.draw(prefix, &input)
		return true
	}
	pressCtrlC := func() bool {
		disarmEscape()
		if t.settingCheck.answer != nil {
			t.settingCheck.cancel()
			return false
		}
		if picker != nil || waiting != nil || shortcutModel {
			disarmExit()
			interrupt()
			return false
		}
		if cancelScheduledCompaction() {
			return false
		}
		if workingTurn && (len(input.text) > 0 || len(t.images) > 0) {
			disarmExit()
			input.clear()
			t.images = nil
			t.draw(prefix, &input)
			return false
		}
		if time.Now().Before(t.exitDeadline) {
			return true
		}
		disarmExit()
		const window = 3 * time.Second
		t.exitDeadline = time.Now().Add(window)
		exitTimer = time.NewTimer(window)
		exitExpired = exitTimer.C
		t.images = nil
		if !t.raw {
			t.print("Press Ctrl+C again to exit.\n")
		}
		if stopping := interrupt(); t.raw && done != nil && !stopping {
			t.draw(prefix, &input)
		}
		return false
	}
	var switching *provider.Client
	var pendingVercel *gateway.VercelActivation
	var googleLoginNotice string
	var gatewaySource string
	var restoreEcho func()
	defer func() {
		if restoreEcho != nil {
			restoreEcho()
		}
	}()
	var switchCtx context.Context
	startSwitch := func(protocol string, login bool, source string) {
		target := t.NewProvider(protocol)
		googleLoginNotice = ""
		pendingVercel = nil
		gatewaySource = ""
		if target.Protocol == "gateway" && target.Connection == nil {
			gatewaySource = source
		} else {
			target.GoogleCredentialSource = source
		}
		ctx, stop := context.WithCancel(turns)
		cancel, switchCtx, switching = stop, ctx, target
		done = make(chan error, 1)
		t.print("Connecting to " + protocol + "…\n")
		var ui googleauth.LoginUI
		var grokInput *loginInput
		var keyInput *hiddenKeyInput
		keyLabel := "Gemini API key"
		storeKey := gateway.SaveGeminiKey
		if protocol == "gateway" {
			keyLabel, storeKey = "Gateway API key", gateway.SaveGatewayKey
		}
		if login && (source == profile.GeminiAPIKey || source == "stored_key") {
			if !t.raw && inputOK && term.IsTerminal(inputFile.Fd()) {
				var err error
				restoreEcho, err = hideInputEcho(inputFile)
				if err != nil {
					done <- fmt.Errorf("cannot hide key input: %w", err)
					return
				}
			}
			draft := input
			keySetupDraft, input = &draft, composer{keyProvider: protocol}
			keyInput = newHiddenKeyInput()
			loginPaste = &loginInput{key: keyInput}
			wireClipboard.abandon()
			prefix = keyLabel + " (hidden)> "
			t.draw(prefix, &input)
		} else if login && target.Protocol == "grok" && target.Connection == nil {
			grokInput = &loginInput{lines: make(chan string, 4)}
			loginPaste = grokInput
			prefix = "Grok sign-in code> "
			wireClipboard.abandon()
			t.draw(prefix, &input)
		} else if login && target.Protocol == "google" && target.Connection == nil {
			target.GoogleCredentialSource = profile.GoogleSubscription
			loginPaste = &loginInput{lines: make(chan string, 4)}
			prefix = "Callback URL> "
			if t.raw {
				prefix = "Callback URL (hidden)> "
			}
			wireClipboard.abandon()
			t.draw(prefix, &input)
			ui = googleauth.LoginUI{
				Present: func(link string) {
					t.print("Open this URL to sign in with Google:\n" + link + "\nPaste the full callback URL if your browser cannot reach 127.0.0.1.\n")
					mcp.OpenBrowser(ctx, link)
				},
				Notice: func(s string) { t.print(s + "\n") }, ReadLine: loginPaste.read,
			}
			ui.ConfirmConsent = func(ctx context.Context) (bool, error) {
				t.print("Google did not grant permission to run Gemini models on your plan. Retry sign-in and ask for permission again? [y/N]\n")
				answer, err := ui.ReadLine(ctx)
				answer = strings.TrimSpace(answer)
				return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"), err
			}

		}
		go func(result chan error) {
			if login && protocol == "gateway" && source == "fx_login" {
				if err := t.vercelDeviceLogin(ctx); err != nil {
					result <- err
					return
				}
				selected, err := gateway.PrepareVercelTeam(ctx, t.Storage, target.ConnectionID())
				if err == nil {
					target.SelectModel(selected.Model)
					pendingVercel = &selected
				}
				result <- err
				return
			}
			if grokInput != nil {
				err := gateway.GrokLogin(ctx, func(link string) {
					t.print("Open this URL to sign in with Grok:\n" + link + "\nIf needed, paste the code shown by xAI.\n")
					mcp.OpenBrowser(ctx, link)
				}, grokInput.read)
				if err != nil {
					result <- err
					return
				}
			}
			if keyInput != nil {
				if err := keyInput.save(ctx, storeKey); err != nil {
					result <- err
					return
				}
				t.print(keyLabel + " saved.\n")
			}
			if protocol == "gateway" && source != "" {
				id, err := target.PrepareGatewaySource(ctx, t.Storage, source)
				if err == nil {
					target.SelectModel(id)
				}
				result <- err
				return
			}
			if ui.Present != nil {
				email, err := googleauth.Login(ctx, ui)
				if err != nil {
					result <- err
					return
				}
				googleLoginNotice = googleauth.ConnectedNotice(email)
				_ = googleauth.RetryDisconnect(ctx)
			}
			var signIn func(context.Context) error
			if protocol == "codex" && target.Connection == nil {
				signIn = func(ctx context.Context) error { return target.Login(ctx, func(s string) { t.print(s + "\n") }) }
			}
			id, _, err := target.PrepareSelection(ctx, t.Storage, "", signIn)
			target.SelectModel(id)
			result <- err
		}(done)
	}
	var teamChoices *gateway.TeamSelection
	var teamAction string
	var chosenTeam gateway.TeamSwitch
	var teamTarget *provider.Client
	startTeams := func(teamID string, oauth bool) {
		ctx, stop := context.WithCancel(turns)
		cancel, switchCtx = stop, ctx
		pendingVercel = nil
		done = make(chan error, 1)
		teamAction = "list"
		if oauth {
			teamAction = "oauth"
		}
		var preferred string
		if teamID != "" {
			teamAction = "apply"
			teamTarget = t.NewProvider("gateway")
			if client.Protocol == "gateway" {
				preferred = t.Model
			}
			t.print("Checking Gateway access…\n")
		} else {
			t.print("Loading Vercel teams…\n")
		}
		go func(result chan error) {
			var err error
			if teamID == "" {
				teamChoices, err = gateway.LoadTeams(ctx)
			} else {
				if preferred == "" {
					preferred, err = profile.Model(t.Storage, teamTarget.ConnectionID())
				}
				if err == nil {
					chosenTeam, err = teamChoices.Apply(ctx, teamID, preferred, client.Protocol == "gateway", func(page, code string) { t.print("Open " + page + " and verify code " + code + ".\n") })
					if err == nil {
						var selected gateway.VercelActivation
						selected, err = chosenTeam.PrepareActivation(ctx)
						if err == nil {
							pendingVercel = &selected
						}
					}
				}
			}
			result <- err
		}(done)
	}
	chooseProvider := func(target string, login, showMethods bool) {
		if showMethods && target == "gateway" && input.gatewayMethods {
			command := "/provider"
			if login {
				command = "/login"
			}
			input.set(command + " gateway ")
			input.slash.update(&input)
			t.draw(prefix, &input)
			return
		}
		if showMethods && target == "google" {
			candidate := t.NewProvider(target)
			if candidate.Connection == nil {
				picker = t.googleCredentialPicker(candidate, client)
				prefix = picker.prefix()
				t.drawPicker(picker, prefix)
				return
			}
		}
		if login && target == "gateway" && input.gatewayMethods {
			startTeams("", false)
		} else {
			startSwitch(target, login, "")
		}
	}
	// A catalog lookup from a shortcut has its own lifetime. The foreground
	// request keeps its cancellation handle while the user changes model settings.
	type catalogReply struct {
		models []provider.CatalogModel
		err    error
	}
	// Allow a quick lookup to resolve the command, but never hold the
	// interactive prompt for a network timeout.
	const speedLookupGrace = 250 * time.Millisecond
	var speedWait <-chan time.Time
	var shortcutCatalog chan catalogReply
	var cancelShortcutCatalog context.CancelFunc
	const inlineCatalog = "inlineCatalog"
	type catalogShortcut struct {
		completeEffort bool
		anchorEffort   bool
		command        string
		preset         map[string]any
		picker         *sessionPicker
	}
	var pendingShortcuts []catalogShortcut
	var shortcutSession *session.Session
	var shortcutProvider *provider.Client
	var shortcutModelID string
	stopShortcutCatalog := func() {
		if cancelShortcutCatalog != nil {
			cancelShortcutCatalog()
		}
		cancelShortcutCatalog, shortcutCatalog, speedWait = nil, nil, nil
	}
	defer stopShortcutCatalog()
	loadCatalog := func(command string) {
		speed := isSpeedCommand(command)
		if command == inlineCatalog || speed || workingTurn && (command == "Ctrl-T" || command == "Ctrl-P" || command == "preset" || strings.HasPrefix(command, "/model ") || strings.HasPrefix(command, "/effort ")) {
			action := catalogShortcut{command: command, preset: preset, picker: picker}
			if shortcutCatalog != nil && shortcutSession == t.Agent.Session && shortcutProvider == client && shortcutModelID == t.Model {
				if speed && speedWait == nil {
					speedWait = time.After(speedLookupGrace)
				}
				pendingShortcuts = append(pendingShortcuts, action)
				return
			}
			stopShortcutCatalog()
			ctx, stop := context.WithCancel(turns)
			reply := make(chan catalogReply, 1)
			shortcutCatalog, cancelShortcutCatalog = reply, stop
			shortcutSession, shortcutProvider, shortcutModelID = t.Agent.Session, client, t.Model
			pendingShortcuts = []catalogShortcut{action}
			if speed {
				speedWait = time.After(speedLookupGrace)
			} else if command != inlineCatalog {
				t.print("Loading models…\n")
			}
			go func(target *provider.Client) {
				models, err := target.PickerModels(ctx)
				reply <- catalogReply{models, err}
			}(client)
			return
		}
		stopShortcutCatalog()
		ctx, stop := context.WithCancel(turns)
		cancel = stop
		done = make(chan error, 1)
		catalogCommand = command
		t.print("Loading models…\n")
		var rows []provider.CatalogModel
		catalogResult = &rows
		go func(target *provider.Client, result chan error) {
			var err error
			rows, err = target.PickerModels(ctx)
			result <- err
		}(client, done)
	}
	applyCatalog := func(command string) {
		switch command {
		case "settings":
			if settingsMenu != nil {
				settingsMenu.catalog = catalog
				for _, change := range settingsMenu.pending {
					if err := t.changeAgentSetting(settingsMenu, change); err != nil {
						t.print(err.Error() + "\n")
					}
				}
				settingsMenu.pending = nil
				t.drawSettings(settingsMenu, historyEnabled)
			}
			return
		case "preset":
			t.applyShortcutPreset(client, catalog, preset)
		case "/model", "Ctrl-P":
			query := ""
			if command == "Ctrl-P" && picker != nil {
				query = picker.query
			}
			picker = t.modelPicker(catalog)
			if picker == nil {
				shortcutModel = false
			} else if query != "" {
				picker.filter(query)
			}
		case "Ctrl-T":
			picker = t.effortPicker(catalog, nil, true)
		default:
			fields := strings.Fields(command)
			if fields[0] == "/model" {
				t.typedModel(client, catalog, strings.TrimPrefix(command, "/model"), false)
			} else {
				picker = t.effortPicker(catalog, fields[1:], false)
			}
		}
		if picker != nil {
			prefix = picker.prefix()
			t.drawPicker(picker, prefix)
		} else {
			prefix = "gx> "
			t.draw(prefix, &input)
		}
	}
	openModelCatalog := func() {
		t.hide()
		shortcutModel = true
		picker = nil
		if t.raw && client.Connection != nil {
			picker = t.modelPicker(catalog)
			if catalog == nil || time.Since(catalogLoaded) >= 5*time.Second {
				picker.loading = catalog == nil
				picker.retryCatalogAt = time.Now()
			}
			prefix = picker.prefix()
			t.drawPicker(picker, prefix)
			return
		}
		if catalog == nil || time.Since(catalogLoaded) >= 5*time.Second {
			// Keep early filter keystrokes in the picker while the catalog loads.
			picker = &sessionPicker{label: "Model", loading: true, all: []pickerItem{}}
			prefix = picker.prefix()
			loadCatalog("Ctrl-P")
			t.drawPicker(picker, prefix)
		} else {
			applyCatalog("Ctrl-P")
		}
	}
	var checkedSession *session.Session
	pasteEvents, terminalClipboardProven := t.raw, false
	httpChanged := make(chan struct{}, 1)
	var authMenu *mcpMenu
	startMCPCommand := func(args []string, selected *mcp.ServerCompletion) {
		if selected == nil && mcp.WantsHelp(args) {
			var out strings.Builder
			if err := t.Agent.MCP.ShellCommand(turns, t.Agent.Profile, "", args, &out, &out); err != nil {
				fmt.Fprintln(&out, err)
			}
			t.print(out.String())
			t.draw(prefix, &input)
			return
		}
		ctx, stop := context.WithCancel(turns)
		cancel = stop
		done = make(chan error, 1)
		if args[0] == "login" {
			loginPaste = &loginInput{lines: make(chan string, 4), commands: make(chan string, 1)}
			t.Agent.MCP.LoginCommands = loginPaste.commands
			t.Agent.MCP.LoginReadLine = loginPaste.read
			prefix = "Callback URL> "
			if t.raw {
				prefix = "Callback URL (hidden)> "
			}
			wireClipboard.abandon()
			t.draw(prefix, &input)
		}
		go func(result chan error, args []string) {
			var out strings.Builder
			cwd, err := os.Getwd()
			if err == nil {
				var output io.Writer = &out
				if args[0] == "login" || args[0] == "add" {
					output = modOutput{t}
				}
				if selected != nil {
					err = t.Agent.MCP.MenuAuth(ctx, t.Agent.Profile, cwd, *selected, args[0], output)
				} else {
					err = t.Agent.MCP.ShellCommand(ctx, t.Agent.Profile, cwd, args, output, output)
					if err == nil && args[0] == "add" && t.raw && ctx.Err() == nil {
						t.Agent.MCP.StartConfigured(turns, t.Agent.Profile, cwd, httpChanged)
					}
				}
			}
			t.print(out.String())
			if errors.Is(err, mcp.ErrReported) {
				err = nil
			}
			result <- err
		}(done, args)
	}

	var clipboard clipboardRead
	// Replay keystrokes following Ctrl-V in input order once the clipboard arrives.
	clipboardKeys := make(chan inputEvent, 64)
	defer clipboard.stop()
	focusedChildDraft := func() *composer {
		if pager != nil && pager.agents != nil {
			l := pager.agents
			if !l.browsing && l.help == nil && !l.showingUsage() && !l.showingApproval() && l.index(l.selected) > 0 {
				return l.draft()
			}
		}
		return nil
	}
	clipboardNotice := func(message string) {
		if focusedChildDraft() != nil {
			pager.agents.notice = clean(message)
			pager.render(t, 0)
		} else {
			t.print(message + "\n")
		}
	}
	applyChildClipboard := func(draft *composer, result clipboardResult) {
		if draft != focusedChildDraft() {
			return
		}
		if result.text != "" {
			pager.agents.editChild(inputEvent{pasted: true, line: result.text}, t.launchDirectory(), "")
		}
		if result.image != nil && draft.insertImage(result.image) {
			result.notice = "attached image: " + result.image.Name
		}
		files.update(draft, t.Agent.Workspace)
		if result.notice != "" {
			pager.agents.notice = clean(result.notice)
		}
		pager.render(t, 0)
	}
	startClipboard := func(imageOnly bool) {
		if t.raw && (remoteClipboard() || terminalClipboardProven && runtime.GOOS != "darwin") {
			if wireClipboard.timer != nil {
				clipboardNotice("still waiting for the clipboard image from the terminal")
				return
			}
			wireClipboard.start()
			wireClipboard.target = pasteTarget{child: focusedChildDraft()}
			if err := t.writeClipboardControl(clipboardImageRequest); err != nil {
				wireClipboard.reset()
				clipboardNotice("could not request the clipboard image")
			}
			return
		}
		if imageOnly && runtime.GOOS != "darwin" && !remoteClipboard() {
			clipboardNotice("Local clipboard image capture requires macOS. Use /image to attach a file.")
			return
		}
		if imageOnly {
			clipboardNotice("reading clipboard")
		}
		clipboard.start(runtime.GOOS, imageOnly)
		clipboard.child = focusedChildDraft()
	}

	var rexResult <-chan bool
	rexStarted := false
	rexCtx, stopRex := context.WithCancel(context.Background())
	defer func() {
		stopRex()
		if rexResult != nil {
			<-rexResult
		}
	}()
	reportResume := func() {
		if t.ProgramResume == nil {
			return
		}
		folder := t.reportResume()
		if folder == "" || rexStarted {
			return
		}
		rexStarted = true
		result := make(chan bool, 1)
		rexResult = result
		go func() { result <- rex.Install(rexCtx, t.Storage, t.Repo, filepath.Dir(folder)) }()
	}
	var renamer *rex.Renamer
	if t.raw {
		renamer = rex.StartRenamer(t.Repo)
		if renamer != nil {
			defer renamer.Close()
		}
	}
	var lastTitle, fallbackTab string
	var tab tabActivity
	var tabTimer *time.Timer
	var tabTick <-chan time.Time
	var tabDeadline time.Time
	settledStatus := programIdle
	t.joinForSessionSwitch = func() (int, error) {
		stopModelCommand()
		if done == nil {
			return 0, nil
		}
		if !workingTurn || cancelTurn == nil {
			return 0, errors.New("another command is running")
		}
		cause := new(agent.SessionSwitch)
		cancelTurn(cause)
		err := <-done
		directChildID = ""
		childFinished = nil
		done, cancel, cancelTurn = nil, nil, nil
		workingTurn = false
		settledStatus = programIdle
		disarmEscape()
		if progressTimer != nil {
			progressTimer.Stop()
			progressTimer, progressTick = nil, nil
			t.resetTurnProgress()
		}
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, cause) {
			return cause.Stopped(), err
		}
		return cause.Stopped(), nil
	}
	defer func() { t.joinForSessionSwitch = nil }()
	childRecords := make(childProgramRecords)
	var lastStatus string
	var screenStatus screenProgramStatus
	var compacted bool
	if t.raw {
		fallbackTab = workspaceTab(t.Repo)
		tab.progress = supportsTabProgress(os.Getenv)
		defer func() {
			if tabTimer != nil {
				tabTimer.Stop()
			}
			end := childRecords.update(nil, nil, nil) + clearTitle + clearProgramStatus
			if tab.progress {
				end += clearProgress
			}
			_ = t.writeControl(end)
		}()
	}
	snapshotInstance := func() instanceSnapshot {
		current := t.Agent.Session.ID()
		if pager != nil && pager.agents != nil {
			current = pager.agents.selected
		}
		hostList.selected = current
		hostList.refresh(t)
		return instanceSnapshot{t.instance, t.Agent.Session, hostList.matches, hostList.selected, t.currentPalette(t.colorEnabled())}
	}
	// A confirmed roster close can land between a parent's request and its
	// mailbox wait. Keep the original session address until the scheduler
	// accepts it, while the terminal continues handling input and questions.
	type pendingClose struct {
		row    session.LiveAgent
		finish func(error)
	}
	var pendingCloses []pendingClose
	var closeTick <-chan time.Time
	closeOrQueue := func(row session.LiveAgent, finish func(error)) (bool, error) {
		if modelCommandChild != nil && (row.ID == modelCommandChild.ID || strings.HasPrefix(modelCommandChild.Address, row.Address+"/")) {
			cancelModelCommand()
		}
		err := t.Agent.CloseListedChild(row, done != nil)
		if !errors.Is(err, agent.ErrParentBusy) {
			return false, err
		}
		pendingCloses = append(pendingCloses, pendingClose{row, finish})
		if closeTick == nil {
			closeTick = time.After(25 * time.Millisecond)
		}
		return true, nil
	}
	defer func() {
		for _, request := range pendingCloses {
			request.finish(context.Canceled)
		}
	}()
	var needsHTTPCollection bool
	var startupTick <-chan time.Time
	if t.raw {
		startupTick = time.After(500 * time.Millisecond)
	}
	var observed *session.Session
	var saved <-chan struct{}
	if t.raw && t.ProgramResume != nil {
		defer func() {
			if runErr == nil {
				if frame := t.ProgramResume.clear(resumeHeader()); frame != "" {
					_ = t.writeControl(frame)
				}
			}
		}()
	}
	canRestart := func() bool {
		held := workingTurn && t.Agent.ReadyForUpdate()
		if len(pendingCloses) > 0 || done != nil && !held || waiting != nil || len(pendingQuestions) > 0 || childFinished != nil && !held || pager != nil || picker != nil || workspacePicker != nil || statusOffset >= 0 || loginPaste != nil || pendingProfile || waitingStartup || browser != nil || settingsMenu != nil || helpMenu != nil || usage.open {
			return false
		}
		if input.hasUnsentDraft() || len(t.images) != 0 || len(initialEvent) > 0 || len(clipboardKeys) > 0 || clipboard.result != nil || wireClipboard.timeout != nil || launchPrompt != "" || len(input.slash.items) > 0 || input.files != nil && !input.files.dismissed {
			return false
		}
		for _, draft := range childDrafts {
			if draft != nil && draft.hasUnsentDraft() {
				return false
			}
		}
		if held {
			// Pending prompts are durable and follow the resumed turn.
			return true
		}
		return !t.Agent.Session.HasPendingTurn() && !t.Agent.Session.HasPendingForegroundWork() && len(t.Agent.ActiveSubagents()) == 0 && !t.Agent.Workspace.ShellJobsBlockRestart()
	}
	dismissResume := func() {
		if picker != nil && picker.label == "Resume" {
			opening.stop()
			t.hide()
			picker, prefix, launchPrompt = nil, "gx> ", ""
		}
	}
	dismissForAgents := func() {
		dismissResume()
		if shortcutModel {
			interrupt()
		} else if picker != nil && (picker.label == "Model" || picker.previous != nil || picker.label == "Effort") {
			t.hide()
			picker, prefix = nil, "gx> "
		}
	}
	checkInstanceMenu := func() {
		if t.instance != nil && t.instance.dismissPicker.Swap(false) {
			dismissForAgents()
		}
	}
	focusAgent := func(id string) bool {
		if pager != nil && pager.agents != nil && !pager.agents.browsing && pager.agents.selected == id {
			return true
		}
		if pager != nil {
			if pager.agents != nil {
				leaveAgentView()
			} else {
				closePager()
			}
		}
		statusOffset = -1
		settingsMenu = nil
		helpMenu = nil
		browser = nil
		usage.close()
		dismissForAgents()
		if id != t.Agent.Session.ID() {
			list := &agentList{history: &recall, drafts: childDrafts, selected: id}
			list.refresh(t)
			if list.selected != id {
				return false
			}

			if waiting.childRecoveryCard() && waiting.childID == id {
				list.notice = waiting.childRecoveryHint()
			}
			pager = &transcriptPager{agents: list, follow: true, color: t.colorEnabled(), palette: t.currentPalette(t.colorEnabled())}
			if waiting != nil && waiting.childID == id && waiting.approval != nil {
				list.approval = waiting
			}
			t.openViewer(true)
			pager.render(t, 0)
			pagerTimer = time.NewTicker(400 * time.Millisecond)
			pagerTick = pagerTimer.C
			return list.selected == id
		}
		return true
	}
	var refreshPicker pickerRefresh
	defer func() { refreshPicker.watch(turns, nil) }()
	for {
		checkInstanceMenu()
		// Hold the request until the selection and any asynchronous model
		// hooks finish. A cancelled or refused change must never resend.
		if recoveryPicker != nil && !shortcutModel && t.settingCheck.answer == nil {
			answer := ""
			if t.modelCommits != beforeRecovery {
				answer = "switched"
			}
			recoveryPicker.response <- answer
			recoveryPicker = nil
		}
		if draftSession != t.Agent.Session {
			draftSession = t.Agent.Session
			restored, err := restoreDraft()
			if err != nil {
				return err
			}
			if restored && picker == nil {
				t.draw(prefix, &input)
			}
		}
		if (t.raw || t.instance != nil) && observed != t.Agent.Session {
			settledStatus = programIdle
			lastTitle = ""
			observed = t.Agent.Session
			saved = observed.WhenSaved()
			if t.instance != nil {
				t.instance.sessionChanged(observed)
			}
			select {
			case <-saved:
				saved = nil
				if t.raw {
					reportResume()
				}
			default:
			}
		}
		var titleDone <-chan struct{}
		if t.raw {
			title, pending := observed.TitleAndPendingGeneration()
			titleDone = pending
			if title != lastTitle {
				lastTitle = title
				if renamer != nil && t.rexSessionRename {
					renamer.Request(title)
				}
			}
		}
		if input.limitRejected {
			input.limitRejected = false
			t.print(pasteLimitNotice + "\n")
		}

		if done == nil && childFinished == nil {
			t.Agent.Workspace.SyncDirectories()
		}
		// The workspace index is shared. Only the visible draft owns a ranking job.
		nextDraft := cmp.Or(focusedChildDraft(), &input)
		switched := nextDraft != fileDraft
		fileDraft = nextDraft
		if t.raw && files.ensureScope(t.Agent.Workspace) && fileDraft.files != nil {
			files.update(fileDraft, t.Agent.Workspace)
		} else if fileDraft.files == nil || fileDraft.files.dismissed {
			files.stopJob()
		} else if switched {
			files.retry(fileDraft)
		}
		if pendingProfile && picker == nil {
			if err := t.Agent.Session.SetAgentProfile(launchProfile); err != nil {
				return err
			}
			if client, ok := t.Agent.Provider.(*provider.Client); ok && launchProfile.Model != "" && !t.LaunchDefaults.ModelOverride {
				id := launchProfile.Model
				if err := t.Agent.Session.SetModel(client.SessionConnectionID(), id); err != nil {
					return err
				}
				if err := t.Agent.Session.TrackLive(id); err != nil {
					return err
				}
				t.Model = id
				client.SelectModel(id)
				t.refreshContextLabel()
			}
			if launchProfile.Effort != "" {
				if err := t.Agent.Session.SetEffort(launchProfile.Effort); err != nil {
					return err
				}
			}
			t.Agent.Session.SetLaunchEffort(t.LaunchDefaults.Effort)
			t.Agent.MCP.AgentServers = launchProfile.Servers
			pendingProfile = false
		}
		if waitingStartup && picker == nil {
			waitingStartup = false
			id := ""
			if startupPicker != nil && t.Agent.Session.SavedID() != "" {
				id = t.Agent.Session.ID()
			}
			if err := t.instance.command("startup", id); err != nil {
				return err
			}
		}
		if done == nil && picker == nil && checkedSession != t.Agent.Session {
			checkedSession = t.Agent.Session
			input.lastImageID = max(input.lastImageID, checkedSession.NextAttachmentID()-1)
			if t.Agent.ChildProvider != nil {
				if err := t.Agent.Session.RestoreNestedTasks(); err != nil {
					return err
				}
			}
			pendingTurn := t.Agent.Session.HasPendingTurn()
			if pendingTurn || t.Agent.ChildProvider != nil && t.Agent.Session.HasPendingForegroundWork() {
				t.hide()
				if t.continueUpdate {
					t.print("continuing the turn after the update\n")
					t.continueUpdate = false
				} else if pendingTurn {
					t.print("Resuming the interrupted request\n")
				}
				ctx := startTurnContext()
				done = make(chan error, 1)
				workingTurn = true
				if t.raw {
					t.startTurnClock()
				}
				go func(result chan error) { result <- t.Agent.ResumeRequest(ctx) }(done)
			}
		}
		if launchPrompt != "" && picker == nil && done == nil {
			initialEvent <- inputEvent{line: launchPrompt, submit: true}
			launchPrompt = ""
		}
		if t.colorEnabled() && profile.NamedThemeFollowsBackground(t.currentTheme()) {
			if monitor.timeout == nil && time.Now().After(monitor.rearm) {
				_ = t.writeControl(enableThemeReports)
				monitor.rearm = time.Now().Add(30 * time.Second)
			}
		} else if !monitor.rearm.IsZero() {
			_ = t.writeControl(disableThemeReports)
			monitor = themeMonitor{}
		}
		source := events
		if clipboard.result == nil && len(clipboardKeys) > 0 {
			source = clipboardKeys
		} else if len(clipboardKeys) == cap(clipboardKeys) {
			source = nil
		}
		if len(initialEvent) > 0 {
			source = initialEvent
		}
		if t.raw {
			children := t.Agent.ActiveSubagents()
			if t.instance != nil {
				childOnScreen := pager != nil && pager.agents != nil && pager.agents.selected != observed.ID()
				t.instance.reportActivity(observed.ID(), childOnScreen, t.Agent.EndedTurns(), children, waiting, pendingQuestions)
			}
			status := settledStatus
			if pager != nil && pager.agents != nil && pager.agents.selected != observed.ID() {
				status = screenStatus.childStatus(t.Agent, pager.agents.selected, children, waiting, pendingQuestions)
			} else {
				screenStatus = screenProgramStatus{}
				switch {
				case waiting != nil && (pager == nil || pager.agents == nil || pager.agents.approval != waiting):
					status = waiting.status
				case workingTurn || manualCompaction:
					status = programWorking
					if pager != nil && pager.agents != nil && pager.agents.browsing {
						for i := range pendingQuestions {
							q := &pendingQuestions[i]
							if (q.childID == "" || q.childID == observed.ID()) && q.ctx.Err() == nil {
								status = q.programFrame()
								break
							}
						}
					}
				}
			}
			// Keep external session renames tied to main. The terminal
			// title follows the visible conversation, including previews.
			title := lastTitle
			if pager != nil && pager.agents != nil {
				title = pager.agents.tabTitle(title)
			}
			tab.base = tabBase(title, fallbackTab)
			state := tabIdle
			switch {
			case status == programWorking:
				state = tabWorking
			case status == programError:
				state = tabFailed
			case strings.HasPrefix(status, programPrefix+"blocked") || waiting != nil && pager == nil:
				state = tabBlocked
			}
			wire, wake := tab.update(time.Now(), state)
			if status != lastStatus {
				wire += status
				lastStatus = status
			}
			wire += childRecords.update(children, waiting, pendingQuestions)
			if wire != "" {
				_ = t.writeControl(wire)
			}
			if wake != tabDeadline {
				tabDeadline = wake
				if wake.IsZero() {
					tabTimer.Stop()
					tabTick = nil
				} else {
					if tabTimer == nil {
						tabTimer = time.NewTimer(time.Until(wake))
					} else {
						tabTimer.Reset(time.Until(wake))
					}
					tabTick = tabTimer.C
				}
			}
		}
		if t.raw && (workingTurn || manualCompaction) && progressTimer == nil {
			progressTimer = time.NewTicker(100 * time.Millisecond)
			progressTick = progressTimer.C
		}
		// The roster previews conversations. Park the active prompt only once
		// the user enters another conversation, so Escape can restore it.
		if waiting != nil && pager != nil && pager.agents != nil && !pager.agents.browsing && !waiting.visibleIn(pager) {
			if pager.agents.approval == waiting {
				pager.agents.approval = nil
			} else {
				draft := input
				waiting.replyDraft = &draft
				input, prefix = savedDraft, "gx> "
			}
			pendingQuestions = append(pendingQuestions, *waiting)
			waiting = nil
		}
		pendingQuestions = slices.DeleteFunc(pendingQuestions, func(q question) bool { return q.ctx.Err() != nil })
		readyQuestion := slices.IndexFunc(pendingQuestions, func(q question) bool {
			return (recoveryOwner == "" || q.childID == recoveryOwner) && q.visibleIn(pager)
		})
		if waiting == nil && t.settingCheck.childReply == nil && readyQuestion >= 0 {
			q := pendingQuestions[readyQuestion]
			q.openedAt = time.Now()
			pendingQuestions = slices.Delete(pendingQuestions, readyQuestion, readyQuestion+1)
			if q.childRecoveryCard() && pager != nil && pager.agents != nil && !pager.agents.browsing && pager.agents.selected == q.childID {
				savedDraft, input = input, composer{}
				waiting = &q
				pager.agents.notice = q.childRecoveryHint()
				pager.render(t, 0)
				continue
			}
			if q.submitModel != nil && q.modelPicker == nil {
				q.submitModel(q.response)
				if modelCommandChild != nil && t.settingCheck.childReply == q.response {
					t.settingCheck.report = func(message string) {
						modelCommandNotice = strings.TrimSpace(message)
						t.print(message)
					}
				}
				continue
			}
			if q.approval != nil && q.childID != "" && pager != nil && pager.agents != nil && !pager.agents.browsing && pager.agents.selected == q.childID {
				waiting = &q
				pager.agents.approval = &q
				pager.agents.approvalOffset = 0
				pager.render(t, 0)
				continue
			}
			if q.modelPicker != nil && pager != nil && pager.agents != nil && !pager.agents.browsing && pager.agents.selected == q.childID {
				q.returnChild = q.childID
			}
			closePager()
			disarmEscape()
			wireClipboard.abandon()
			clipboard.stop()
			if len(clipboardKeys) > 0 {
				clipboardKeys = make(chan inputEvent, cap(clipboardKeys))
			}
			t.hide()
			if statusOffset >= 0 && panelFields != nil && settingsMenu == nil && helpMenu == nil && browser == nil && !usage.open {
				suspendedPanel = statusOffset
			}
			statusOffset = -1
			settingsMenu = nil
			helpMenu = nil
			browser = nil
			usage.close()
			savedDraft = input
			input = composer{}
			if q.replyDraft != nil {
				input = *q.replyDraft
			}
			waiting = &q
			dismissResume()
			if q.showOnParent || shortcutModel {
				picker, workspacePicker = nil, nil
				shortcutModel = false
				if catalogCommand == "Ctrl-P" || catalogCommand == "/model" {
					catalogCommand = ""
					cancel()
				}
			}
			if p := q.modelPicker; p != nil {
				t.print(q.text + "\n")
				p.showRows(t)
				t.drawPicker(p, p.prefix())
				continue
			}
			if q.batch != nil {
				waiting.status = q.batch.status()
				t.drawQuestion(q.batch)
				continue
			}
			if t.raw {
				input.approval = q.approval
			}
			prefix = q.prefix
			if prefix == "" {
				prefix = "Allow? [y/N] "
			}
			if input.approval != nil && input.approval.command != nil {
				prefix = "Allow? "
			}
			if !input.approval.hasReview() {
				t.print(q.text + "\n")
			}
			t.draw(prefix, &input)
			continue
		}
		if waiting == nil && suspendedPanel >= 0 {
			if pager == nil && picker == nil && workspacePicker == nil && statusOffset < 0 {
				statusOffset = drawStatus(suspendedPanel)
			}
			suspendedPanel = -1
		}
		var questionDone <-chan struct{}
		if waiting != nil {
			questionDone = waiting.ctx.Done()
		}
		visibleCredits := creditsReply
		if waiting != nil || pager != nil || picker != nil || workspacePicker != nil || statusOffset >= 0 || done != nil {
			visibleCredits = nil
		}
		redraw := func() {
			if pager != nil {
				pager.palette = t.currentPalette(t.colorEnabled())
				pager.render(t, 0)
				return
			}
			if waiting != nil && waiting.modelPicker != nil {
				t.drawPicker(waiting.modelPicker, waiting.modelPicker.prefix())
				return
			}
			if waiting != nil && waiting.batch != nil {
				t.drawQuestion(waiting.batch)
				return
			}
			if workspacePicker != nil {
				t.drawWorkspaceMenu(workspacePicker)
				return
			}
			if statusOffset >= 0 {
				statusOffset = drawStatus(statusOffset)
				return
			}
			if picker != nil {
				t.drawPicker(picker, prefix)
				return
			}
			if t.raw {
				t.mu.Lock()
				hasFrame := t.frame != ""
				t.mu.Unlock()
				if done == nil || waiting != nil || len(input.text) > 0 || hasFrame || t.updateLabel != "" {
					t.draw(prefix, &input)
				} else if w, h, err := t.size(); err == nil {
					t.mu.Lock()
					t.resizeTranscriptLocked(w, h, 1)
					t.mu.Unlock()
				}
			}
		}
		if resetDue {
			finished, err := t.settleResize(resizeWidth, resizeHeight, resizeResetPrefix(pasteEvents, !monitor.rearm.IsZero()))
			if err != nil {
				return err
			}
			resetDue = !finished
		}
		if interactiveTTY {
			t.themes.observe(t.Storage, input.text)
		}
		if monitor.ready && picker == nil && monitor.apply(t) {
			input.refreshThemeMenu(t.themes.options, t.menuTheme())
			if pager != nil {
				pager.cache = nil
			}
			redraw()
		}
		if needsHTTPCollection && done == nil && !workingTurn {
			t.Agent.MCP.CollectStartup()
			needsHTTPCollection = false
			redraw()
		}
		activePicker := picker
		if settingsMenu != nil {
			activePicker = settingsMenu.picker
		}
		if waiting != nil {
			activePicker = waiting.modelPicker
		}
		refreshPicker.watch(turns, activePicker)
		var retryTick <-chan time.Time
		if t.raw && done == nil && !workingTurn && !pendingProfile {
			if next := t.Agent.MCP.NextStartupRetry(); !next.IsZero() {
				retryTick = time.After(time.Until(next))
			}
		}
		if t.monitorsStopped {
			t.monitorsStopped = false
			t.hide()
			t.print("monitors of the earlier conversation were stopped\n")
			redraw()
		}
		catalogOpen := (input.slash.command == "/model" || input.slash.command == "/effort" && supportsCatalogEffort() && client.Connection == nil) && !input.slash.dismissed
		if !catalogOpen && shortcutCatalog != nil && len(pendingShortcuts) == 1 && pendingShortcuts[0].command == inlineCatalog {
			stopShortcutCatalog()
			pendingShortcuts = nil
		}
		if catalogOpen && !input.slash.catalogRequested && catalog == nil && waiting == nil && picker == nil {
			input.slash.catalogRequested = true
			loadCatalog(inlineCatalog)
		}
		var serverMenuTick <-chan time.Time
		if t.raw && input.slash.watchServers && waiting == nil && pager == nil && picker == nil && workspacePicker == nil && statusOffset < 0 {
			serverMenuTick = time.After(time.Until(input.slash.loaded.Add(serverCompletionInterval)))
		}
		if browser != nil {
			serverMenuTick = time.After(time.Until(nextBrowserRefresh))
		}
		if len(pendingSwitches) > 0 && t.settingCheck.answer == nil {
			sw := pendingSwitches[0]
			pendingSwitches = slices.Delete(pendingSwitches, 0, 1)
			t.observeChildSwitch(sw.child, sw.oldModel, sw.newModel)
			redraw()
			continue
		}
		resumeCatalog.cancelUnlessCurrent(picker)
		if opening.owner != nil && opening.owner != picker {
			opening.stop()
		}
		select {
		case <-opening.tick:
			picker.openingLit = !picker.openingLit
			redraw()
		case opened := <-opening.result:
			// The host can open its menu while the result is ready to deliver.
			checkInstanceMenu()
			if !opening.accept(picker, opened) {
				continue
			}
			t.hide()
			err := opened.err
			if err == nil {
				err = t.switchSession(opened.next)
			}
			if err != nil {
				if notice := picker.reportResumeFailure(opened.id, err); notice != "" {
					t.print(notice + "\n")
				}
				redraw()
				continue
			}
			picker = nil
			prefix = "gx> "
			input.clear()
			input.killed = killedText{}
			t.images = nil
			if err := t.presentResumedSession(); err != nil {
				return err
			}
			t.draw(prefix, &input)
		case page := <-resumeCatalog.result:
			if resumeCatalog.receive(picker, page) {
				prefix = picker.prefix()
				if page.err != nil {
					t.print("Unable to list saved sessions: " + gateway.SafeLine(page.err.Error()) + "\n")
				}
				redraw()
			}
		case now := <-watcherTick:
			if t.Agent.UpdateRestart != nil && t.Agent.UpdateRestart.Pending() {
				continue
			}
			_ = t.Agent.Workspace.Monitors.Poll(now, watcherGap, func(frame string) error {
				if waiting != nil || picker != nil || (done == nil && t.Agent.Session.HasPendingTurn()) {
					return session.ErrMonitorQueueBusy
				}
				queued, err := t.Agent.Session.PostMonitorEvent(frame, done != nil)
				if err == nil {
					if queued {
						checkedSession = nil
					}
					t.hide()
					t.print(liveMonitorRow(frame) + "\n")
					redraw()
				}
				return err
			})
			if n := t.Agent.Workspace.Monitors.Count(); n != t.monitorCount {
				t.monitorCount = n
				if t.raw {
					redraw()
				}
			}
		case <-t.resumeWrites.tick():
			width, height, _ := t.size()
			footer := resumeFooter{width: width, height: height, showActivity: height >= 2 && !t.collapseTools}
			if prefix == "gx> " && loginPaste == nil && waiting == nil && picker == nil && pager == nil && statusOffset < 0 {
				footer.draft = prefix + statusLine(string(input.text[:min(len(input.text), 180)]), 180)
				footer.hint = t.escapeHint
			}
			t.resumeWrites.advance(footer)
		case <-titleDone:
		// Refresh the tab and status line on the next pass.
		case <-retryTick:
			t.Agent.MCP.RetryStartup(turns, httpChanged)
			redraw()
		case refreshed := <-refreshPicker.result:
			refreshPicker.watch(turns, nil)
			next := activePicker.refreshedModels(refreshed.rows)
			if refreshed.err != nil && next.retryCatalogAt.IsZero() {
				next.catalogNotice = "Could not refresh model catalog: " + gateway.SafeLine(refreshed.err.Error())
			}
			*activePicker = *next
			if waiting == nil {
				catalog, catalogLoaded = next.modelEntries, time.Now()
				if settingsMenu != nil {
					settingsMenu.catalog = catalog
				} else {
					prefix = picker.prefix()
				}
			}
			if !t.raw {
				activePicker.showRows(t)
			}
			redraw()
		case <-startupTick:
			if done != nil || picker != nil || workingTurn || pendingProfile {
				startupTick = time.After(500 * time.Millisecond)
				continue
			}
			startupTick = nil
			t.Agent.MCP.StartConfigured(turns, t.Storage, t.Agent.Workspace.LaunchDirectory, httpChanged)
			if t.Agent.MCP.ProjectTrustPending() {
				t.print("This repo contains .mcp.json – it's ignored until you trust this folder. Run /trust.\n")
			}
			redraw()
		case <-httpChanged:
			needsHTTPCollection = true
		case <-serverMenuTick:
			if browser != nil {
				before := browser.servers
				valid := browser.update(input.loadServers())
				if !valid && inspecting != nil {
					cancel()
				}
				nextBrowserRefresh = time.Now().Add(serverCompletionInterval)
				if !valid || !slices.Equal(before, browser.servers) {
					t.drawMCPMenu(browser)
				}
				continue
			}
			if input.refreshSlashMenu() {
				redraw()
			}
		case <-instanceNotice:
			redraw()
			if pager == nil && waiting == nil {
				t.paintTurnProgress()
			}
		case <-closeTick:
			closeTick = nil
			request := pendingCloses[0]
			err := t.Agent.CloseListedChild(request.row, done != nil)
			if !errors.Is(err, agent.ErrParentBusy) {
				pendingCloses = slices.Delete(pendingCloses, 0, 1)
				request.finish(err)
				redraw()
			}
			if len(pendingCloses) > 0 {
				closeTick = time.After(25 * time.Millisecond)
			}
		case req := <-instanceClose:
			finish := func(err error) {
				snapshot := snapshotInstance()
				if err == nil && pager != nil && pager.agents != nil && hostList.index(pager.agents.selected) < 0 {
					leaveAgentView()
					snapshot.current = t.Agent.Session.ID()
				}
				req.reply <- instanceCloseResult{snapshot, err}
			}
			if queued, err := closeOrQueue(req.child, finish); !queued {
				finish(err)
			}
		case reply := <-idleProbe:
			reply <- canRestart()
		case label := <-instanceUpdate:
			t.updateLabel = label
			redraw()
		case <-instanceRefresh:
			snapshot := snapshotInstance()
			select {
			case t.instance.host.snapshots <- snapshot:
			case <-instanceStop:
				closeTurns(agent.ErrSessionClosing)
				return nil
			}
		case <-instanceStop:
			closeTurns(agent.ErrSessionClosing)
			return nil
		case <-instanceRedraw:
			checkInstanceMenu()
			n, count := t.instance.position()
			if n == 0 {
				continue
			}
			t.mu.Lock()
			if t.raw {
				fmt.Fprint(t.Out, leaveTranscriptScreen, "\x1b[H\x1b[2J")
				t.frame, t.frameAbove, t.lineOpen = "", 0, false
				t.display.painted, t.display.next = "", len(t.display.entries)
				if w, h, err := t.size(); err == nil && w > 0 && h >= 2 {
					t.repaintTranscriptLocked(w, h, 1, nil)
				}
			}
			if count > 1 {
				fmt.Fprintf(t.Out, "gx %d/%d\r\n", n, count)
			}
			if t.viewerOpen {
				if pager != nil {
					pager.lastFrame = ""
				}
				fmt.Fprint(t.Out, t.enterViewer())
			}
			t.mu.Unlock()
			if t.raw {
				redraw()
			} else {
				t.draw(prefix, &input)
			}
		case sw := <-switches:
			pendingSwitches = append(pendingSwitches, sw)
		case answer := <-t.settingCheck.ready(done != nil && recoveryPicker == nil):
			t.hide()
			if dropped := t.finishSetting(answer); dropped != "" && pager != nil && pager.agents != nil {
				pager.agents.closeError = dropped
			}
			disarmEscape()
			if statusOffset >= 0 {
				statusOffset = drawStatus(statusOffset)
			} else if picker != nil {
				t.drawPicker(picker, prefix)
			} else if pager != nil {
				pager.render(t, 0)
			} else {
				t.draw(prefix, &input)
			}
		case <-recoveryDone:
			recoveryOwner, recoveryDone = "", nil
		case <-questionDone:
			if pager != nil && pager.agents != nil && waiting.childRecoveryCard() && pager.agents.notice == waiting.childRecoveryHint() {
				pager.agents.notice = ""
			}
			if pager != nil && pager.agents != nil && pager.agents.approval != nil {
				pager.agents.approval = nil
				waiting = nil
				pager.render(t, 0)
				continue
			}
			dismissQuestion()
			redraw()
		case <-monitor.timeout:
			monitor.sample = nil
			monitor.settle()
		case options := <-t.themes.result:
			t.themes.receive(t.Storage, options)
			if input.refreshThemeMenu(options, t.menuTheme()) {
				redraw()
			}
		case <-themeTick:
			if t.themes.result == nil && input.slash.command == "/theme" {
				t.themes.request(t.Storage)
			}
			if picker == nil && t.refreshTheme() {
				input.refreshThemeMenu(t.themes.options, t.menuTheme())
				redraw()
			}
		case <-progressTick:
			reportShellNotice()
			if waiting == nil && pager == nil && picker == nil && workspacePicker == nil && statusOffset < 0 {
				t.mu.Lock()
				editing := t.frame != ""
				t.mu.Unlock()
				if editing && prefix == "gx> " && t.drawnActivity != t.hiddenActivity("") {
					t.draw(prefix, &input)
				}
				t.paintTurnProgress()
			}
		case <-pagerTick:
			pager.render(t, 0)
		case <-tabTick:
		case added := <-rexResult:
			rexResult = nil
			if added {
				t.print("gx added its Rex resume rule\n")
			}
		case <-saved:
			saved = nil
			if t.instance != nil {
				t.instance.sessionChanged(observed)
			}
			if t.raw {
				reportResume()
				if statusOffset >= 0 && statusTitle == "Status" {
					statusOffset = drawStatus(statusOffset)
				}
			}
		case <-wireClipboard.timeout:
			if notice := wireClipboard.expire(); notice != "" {
				clipboardNotice(notice)
			}
		case result := <-clipboard.result:
			child := clipboard.child
			clipboard.stop()
			if child != nil {
				applyChildClipboard(child, result)
				continue
			}
			if result.notice != "" {
				t.print(result.notice + "\n")
			}
			if result.image != nil {
				attachClipboardImage(result.image)
			}
			if result.text != "" {
				start, end := input.selectedRange()
				input.autoSpaceCursor = 0
				if err := input.pasteWithImagePaths(t.launchDirectory(), result.text); err != nil {
					t.print("Could not paste image: " + err.Error() + "\n")
				}
				refreshFiles()
				input.slash.update(&input)
				input.updateWorkspaceActions()
				input.pastedSkills(start, end)
			}
			t.draw(prefix, &input)
		case r := <-usage.reply:
			if r.Status != "fetching" {
				usage.reply = nil
				usage.cancel()
				usage.cancel = nil
			}
			usage.replace(r.DashboardSnapshot(usage.report, time.Now()))
			redraw()
		case <-usage.tick:
			usage.refresh(turns, client, true)
			redraw()
		case message := <-visibleCredits:
			creditsReply = nil
			t.hide()
			t.print(message + "\n")
			t.draw(prefix, &input)
		case <-feedbackExpiry:
			feedbackExpiry = nil
			t.compactionFeedback = ""
			if done == nil && picker == nil && pager == nil && workspacePicker == nil && statusOffset < 0 {
				t.draw(prefix, &input)
			}
		case <-escapeExpired:
			disarmEscape()
			t.draw(prefix, &input)
		case <-exitExpired:
			disarmExit()
			if t.raw && picker == nil && waiting == nil && workspacePicker == nil && statusOffset < 0 {
				t.draw(prefix, &input)
			}
		case files.sendScan <- files.scanning:
			files.sendScan = nil
		case catalog := <-files.scanned:
			files.adopt(fileDraft, catalog)
		case files.sendJob <- files.pending:
			files.pending = fileJob{}
			files.sendJob = nil
		case result := <-files.results:
			if files.apply(fileDraft.files, result) {
				if fileDraft != &input {
					pager.render(t, 0)
					continue
				}
				if waiting == nil && picker == nil && workspacePicker == nil && statusOffset < 0 {
					t.draw(prefix, &input)
				}
			}
		case <-resizeSettle:
			resizeSettle = nil
			resetDue = true
			observeResize()
		case <-hostResize:
			observeResize()
			redraw()
		case s := <-signals:
			if resized(s) {
				observeResize()
				if t.instance != nil && t.instance.host.tape != nil {
					t.instance.host.tape.recordSize(t.instance.host.file)
				}
				redraw()
			} else if runtime.GOOS != "windows" {
				closeTurns(agent.ErrSessionClosing)
				return ExitSignal(s.(syscall.Signal))
			} else if s == os.Interrupt {
				if statusOffset >= 0 {
					statusOffset = -1
					settingsMenu = nil
					helpMenu = nil
					browser = nil
					usage.close()
					t.hide()
					t.draw(prefix, &input)
					continue
				}
				if pressCtrlC() {
					return nil
				}
			} else {
				return nil
			}
		case q := <-t.questions:
			if q.ctx.Err() == nil {
				pendingQuestions = append(pendingQuestions, q)
				t.playSound("attention")
			}
		case err := <-childFinished:
			directErr = err
			if t.Agent.Session.HasPendingTurn() && pager != nil && pager.agents != nil && pager.agents.selected == directChildID {
				pager.agents.notice = "Child turn finished. Main is working."
				if err != nil {
					pager.agents.notice = clean(err.Error())
				}
				pager.render(t, 0)
			}
			childFinished = nil
		case visit := <-modelAccess:
			visit(done != nil)
		case <-speedWait:
			// A slow catalog may populate the picker later, but it must
			// never enable a paid tier after asking the user to retry.
			speedWait = nil
			sameTarget := shortcutSession == t.Agent.Session && shortcutProvider == client && shortcutModelID == t.Model
			pendingShortcuts = slices.DeleteFunc(pendingShortcuts, func(action catalogShortcut) bool {
				if !isSpeedCommand(action.command) {
					return false
				}
				if sameTarget {
					if lookup := t.speedCommand(action.command, client, nil, false); lookup != "" {
						switch lookup {
						case "/fast on":
							t.print("Fast mode availability for this model is still loading. Try /fast again in a moment.\n")
						case "/ultrafast on":
							t.print("Ultrafast availability for this model is still loading. Try /ultrafast on again in a moment.\n")
						case "/ultrafast status":
							t.print("Ultrafast mode: requested: off\n")
						}
					}
				}
				return true
			})
			redraw()
		case reply := <-shortcutCatalog:
			stopShortcutCatalog()
			sameTarget := shortcutSession == t.Agent.Session && shortcutProvider == client && shortcutModelID == t.Model
			if sameTarget {
				catalog = reply.models
				if reply.err == nil {
					catalogLoaded = time.Now()
				} else if slices.ContainsFunc(pendingShortcuts, func(a catalogShortcut) bool { return a.command != inlineCatalog && !isSpeedCommand(a.command) }) {
					t.print("Could not load models: " + gateway.SafeLine(reply.err.Error()) + "\n")
				}
			}
			for _, action := range pendingShortcuts {
				if action.command == inlineCatalog {
					if sameTarget && (input.slash.command == "/effort" || input.slash.command == "/model") && !input.slash.dismissed {
						input.slash.modelCatalogFailed = reply.err != nil
						input.slash.update(&input)
					}
					continue
				}
				if action.command == "Ctrl-P" {
					if !shortcutModel || picker == nil || picker != action.picker {
						continue
					}
					retry, _ := shortcutProvider.PickerRetry()
					if sameTarget && (reply.err == nil || !retry.IsZero()) {
						applyCatalog("Ctrl-P")
					} else {
						shortcutModel, picker, prefix = false, nil, "gx> "
					}
					continue
				}
				if !sameTarget {
					continue
				}
				switch {
				case strings.HasPrefix(action.command, "/model "):
					t.typedModel(client, catalog, strings.TrimPrefix(action.command, "/model"), false)
				case isSpeedCommand(action.command):
					t.speedCommand(action.command, client, catalog, true)
				case reply.err != nil:
					continue
				case action.completeEffort:
					query := strings.TrimSpace(strings.TrimPrefix(action.command, "/effort"))
					rows, selected := effortCompletions(t.effortLevels(catalog), t.Agent.Session.ReasoningEffort(), query, action.anchorEffort)
					if len(rows) > 0 {
						t.showEffort(rows[selected].name)
					} else {
						t.effortPicker(catalog, strings.Fields(action.command)[1:], false)
					}
				case action.command == "preset":
					t.applyShortcutPreset(client, catalog, action.preset)
				default:
					t.effortPicker(catalog, strings.Fields(action.command)[1:], action.command == "Ctrl-T")
				}
			}
			pendingShortcuts = nil
			redraw()
		case result := <-modelCommandDone:
			err := result.err
			if result.notice != "" {
				modelCommandNotice = result.notice
			}
			cancelModelCommand()
			if err != nil && !errors.Is(err, context.Canceled) {
				t.print(clean(err.Error()) + "\n")
			}
			if pager != nil && pager.agents != nil && pager.agents.selected == modelCommandChild.ID {
				pager.agents.notice = modelCommandNotice
				if modelCommandNotice == "" {
					pager.agents.notice = "Model: " + clean(modelCommandChild.DisplayLabels(session.AgentDisplayLabels{}).Model)
				}
				if err != nil {
					pager.agents.notice = clean(err.Error())
				}
			}
			modelCommandDone, modelCommandChild, cancelModelCommand = nil, nil, nil
			modelCommandNotice = ""
			redraw()
		case err := <-done:
			prompt := submittedPrompt
			if len(prompt.Images) > 0 {
				input.lastImageID = max(input.lastImageID, t.Agent.Session.NextAttachmentID()-1)
			}
			submittedPrompt = model.Message{}
			if prompt.Content != "" && !errors.Is(err, context.Canceled) && agent.RestoreFailedPrompt(err) {
				// The main draft can be hidden behind a menu or another agent.
				// Only dismiss views that borrowed the main composer.
				if pager != nil && pager.agents != nil && pager.agents.browsing && pager.agents.origin == t.Agent.Session.ID() {
					closePager()
				}
				if pager == nil {
					if usage.open || helpMenu != nil {
						usage.close()
						helpMenu = nil
						statusOffset = -1
						t.hide()
					}
					if shortcutModel && picker != nil {
						stopShortcutCatalog()
						shortcutModel, picker, prefix = false, nil, "gx> "
						t.hide()
					}
				}
				if input.hasUnsentDraft() || len(t.images) > 0 {
					t.frameTrace.Line("worker", "event=restore_failed_prompt_skipped reason=composer_occupied prompt_bytes=%d", len(prompt.Content))
				} else {
					input.clear()
					t.images = input.restoreMessage(prompt)
				}
			}
			wasQuestion := questionInterrupted
			interruptedRetry := interruptingRetry
			interruptingRetry = false
			questionInterrupted = false
			if errors.Is(err, context.Canceled) {
				if workingTurn {
					t.resumeWrites.interrupt()
				}
				if shortcutCatalog != nil && shortcutModel && picker != nil && picker.loading {
					shortcutModel, picker, prefix = false, nil, "gx> "
				}
				stopShortcutCatalog()
			}
			if catalogCommand != "" && catalogResult != nil {
				catalog = *catalogResult
			}
			catalogResult = nil
			if restoreEcho != nil {
				restoreEcho()
				restoreEcho = nil
			}
			restoreKeyDraft()
			if savingKey != nil {
				savingKey.clear()
				t.savingCredential = false
				savingKey = nil
			}
			if loginPaste != nil {
				wireClipboard.abandon()
				clear(loginPaste.draft)
				if loginPaste.key != nil {
					loginPaste.key.clear()
				}
				if loginPaste.commands != nil {
					t.Agent.MCP.LoginReadLine = nil
					t.Agent.MCP.LoginCommands = nil
				}
				loginPaste = nil
				prefix = "gx> "
			}
			if authMenu != nil {
				cancel()
				cancel, done = nil, nil
				browser, authMenu = authMenu, nil
				statusOffset = 0
				if browser.update(input.loadServers()) {
					startInspection(*browser.open)
					if err != nil {
						browser.notice = err.Error()
					}
				}
				t.drawMCPMenu(browser)
				continue
			}
			if inspecting != nil {
				if browser != nil && browser.open == inspecting && browser.update(input.loadServers()) {
					if err != nil {
						browser.notice = err.Error()
					} else {
						browser.detail = details
					}
				}
				inspecting, details = nil, nil
				cancel()
				cancel, done = nil, nil
				redraw()
				continue
			}
			mainRan := directChildID == "" || t.Agent.Session.TurnCount() != initialMainTurns
			if directChildID != "" && err == nil && t.Agent.Session.HasPendingForegroundWork() {
				checkedSession = nil
			}
			if directChildID != "" && pager != nil && pager.agents != nil && pager.agents.selected == directChildID {
				pager.agents.notice = "Child turn finished."
				select {
				case directErr = <-childFinished:
				default:
				}
				if errors.Is(directErr, context.Canceled) {
					pager.agents.notice = "Interrupted. What can gx do differently?"
				} else if directErr != nil {
					pager.agents.notice = clean(directErr.Error())
				}
				if err != nil {
					pager.agents.notice = clean(err.Error())
				}
			}
			childFinished = nil
			directChildID = ""
			t.finishToolTurn()
			if t.raw {
				t.refreshContextLabel()
			}
			if workingTurn && t.raw {
				if err == nil {
					t.playSound("success")
				} else if !errors.Is(err, context.Canceled) {
					t.playSound("error")
				}
				if err == nil && mainRan {
					if summary, ops, ok := t.Agent.Session.LatestCompletedTurn(); ok {
						var recap turnRecap
						for _, op := range ops {
							recap.observe(op)
						}
						t.showTurnRecap(recap, summary)
					}
				}
				t.refreshWorkspaceLabel()
				if notice := shortcuts.Reload(t.Storage, false); notice != "" {
					t.print(notice + "\n")
				}
			}
			hookRunning = false
			wasManual := manualCompaction
			if progressTimer != nil {
				progressTimer.Stop()
				progressTimer = nil
				progressTick = nil
				t.resetTurnProgress()
			}
			if workingTurn || manualCompaction {
				switch {
				case errors.Is(err, context.Canceled):
					settledStatus = programIdle
				case err != nil:
					settledStatus = programError
				case workingTurn || compacted:
					settledStatus = programDone
				default:
					settledStatus = programIdle
				}
			}
			disarmEscape()
			manualCompaction = false
			workingTurn = false
			var vercel *gateway.VercelActivation
			if pendingVercel != nil {
				vercel, pendingVercel = pendingVercel, nil
				target := switching
				if target == nil {
					target = teamTarget
				}
				if err == nil {
					err = target.ApplyVercelSelection(switchCtx, t.Storage, *vercel)
				}
			}
			if switching != nil {
				if err == nil {
					err = switchCtx.Err()
				}
				if err == nil {
					err = t.activateProvider(switching, gatewaySource, vercel)
					if err == nil {
						client = switching
						if googleLoginNotice != "" {
							t.print(googleLoginNotice + "\n")
						}
						catalog = nil
					}
				}
				switching = nil
			}
			cancel()
			cancel = nil
			cancelTurn = nil
			done = nil
			childPickerOpen := modelCommandChild != nil && waiting != nil && waiting.modelPicker != nil && waiting.childID == modelCommandChild.ID && waiting.ctx.Err() == nil
			if waiting != nil && !childPickerOpen {
				closeApprovalScreen()
				if pager != nil && pager.agents != nil && pager.agents.approval == waiting {
					pager.agents.approval = nil
				} else {
					input = savedDraft
				}
				waiting = nil
			}
			if pager != nil {
				pager.render(t, 0)
				if pagerTimer != nil {
					pagerTimer.Stop()
					pagerTimer = nil
					pagerTick = nil
				}
			}
			t.hide()
			if usage.open && (teamAction != "" || client.UsageIdentity() != usage.identity) {
				usage.close()
				statusOffset = -1
				helpMenu = nil
				browser = nil
			}
			if teamAction == "oauth" && (errors.Is(err, gateway.ErrTeamListUnavailable) || errors.Is(err, gateway.ErrNoVercelTeams)) {
				t.print(err.Error() + "\n")
				teamAction, prefix = "", "gx> "
				startSwitch("gateway", false, "fx_login")
				continue
			}
			needsVercelLogin := errors.Is(err, gateway.ErrNoVercelLogin) || gateway.SignInRequired(err)
			if teamAction == "oauth" && err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && os.Getenv("VERCEL_OIDC_TOKEN") != "" {
				if client.Protocol != "gateway" || client.Connection != nil || gateway.LocalRequestAuth().Source != "Vercel OIDC" {
					if !needsVercelLogin {
						t.print(err.Error() + "\n")
					}
					teamAction, prefix = "", "gx> "
					startSwitch("gateway", false, "vercel_oidc_token")
					continue
				}
			}
			if (teamAction == "list" || teamAction == "oauth") && needsVercelLogin {
				exact := teamAction == "oauth"
				teamAction, prefix = "", "gx> "
				if exact || gateway.Credential() == "" {
					startSwitch("gateway", true, "fx_login")
				} else {
					startSwitch("gateway", false, "")
				}
				continue
			}
			var change *agent.RecoveryPickerRequest
			if errors.As(err, &change) && client != nil {
				closePager()
				workspacePicker, picker, settingsMenu, helpMenu, browser = nil, nil, nil, nil, nil
				statusOffset = -1
				usage.close()
				input.files = nil
				if change.Prompt.Content != "" || len(change.Prompt.Images) != 0 {
					input.appendRecoveredPrompt(change.Prompt)
				}
				prefix = "gx> "
				if change.UseGeminiKey {
					startSwitch("google", true, profile.GeminiAPIKey)
					continue
				}
				openModelCatalog()
				if change.Query != "" && picker != nil {
					picker.filter(change.Query)
					prefix = picker.prefix()
					t.drawPicker(picker, prefix)
				}
				continue
			}
			if err != nil && !errors.Is(err, context.Canceled) && (catalogCommand == "/model" || catalogCommand == "Ctrl-P" || catalogCommand == "settings") {
				if when, _ := client.PickerRetry(); !when.IsZero() {
					err = nil // The open picker displays the failure and owns the retry.
				}
			}
			message := ""
			var summaryErr agent.SummaryError
			switch {
			case errors.Is(err, agent.ErrPromptBlocked), wasManual && errors.Is(err, agent.ErrCompactHookBlocked):
				err = nil // The hook already displayed the reason.
			case errors.Is(err, agent.ErrCompactionCancelled):
				message = "Compaction cancelled. Try /compact again when ready."
			case wasManual && err == nil && !compacted:
				message = "No context to compact."
				if t.raw {
					feedbackExpiry = time.After(1500 * time.Millisecond)
				}
			case wasManual && errors.As(err, &summaryErr):
				var classified interface{ FailureKind() string }
				switch {
				case errors.Is(err, model.ErrContextOverflow):
					message = "Context is too large to compact. Choose a model with a larger context window."
				case errors.As(err, &classified) && (classified.FailureKind() == "unauthorized" || classified.FailureKind() == "forbidden"):
					message = "Compaction was not started. Check authentication and try /compact again."
				default:
					message = "Compaction failed. Try /compact again."
				}
			}
			if id := childOperationID; id != "" {
				childOperationID, childOperationNotice = "", ""
				if undoResult != "" {
					message, undoResult = undoResult, ""
				}
				if pager != nil && pager.agents != nil && pager.agents.selected == id {
					switch {
					case message != "":
						pager.agents.notice = message
					case err != nil:
						pager.agents.notice = clean(err.Error())
					default:
						pager.agents.notice = "Context compacted."
					}
					pager.render(t, 0)
					continue
				}
			}
			if message != "" {
				if t.raw {
					t.compactionFeedback = message
				} else {
					t.print(message + "\n")
				}
			} else if errors.Is(err, context.Canceled) {
				if !wasQuestion && interruptedRetry {
					t.print("Interrupted. What can gx do differently?\n")
				} else if !wasQuestion {
					t.print("Interrupted.\n")
				}
			} else if err != nil {
				t.print("Error: " + err.Error() + "\n")
			}
			prefix = "gx> "
			if teamAction != "" {
				action := teamAction
				teamAction = ""
				if err == nil {
					if action == "list" || action == "oauth" {
						picker = t.teamPicker(teamChoices)
						prefix = picker.prefix()
						t.drawPicker(picker, prefix)
					} else {
						if chosenTeam.Warning != "" {
							t.print(chosenTeam.Warning + "\n")
						}
						t.print(fmt.Sprintf("Selected Vercel team: %s (%s).\n", chosenTeam.Name, chosenTeam.Slug))
						catalog = nil
						creditsReply = nil
						teamTarget.SelectModel(chosenTeam.Model)
						teamTarget.TrackGatewayProfile(t.Storage)
						if e := t.activateProvider(teamTarget, "", vercel); e != nil {
							t.print("Error: " + e.Error() + "\n")
						} else {
							client = teamTarget
						}
						teamTarget = nil
						t.draw(prefix, &input)
					}
					continue
				}
			}
			if catalogCommand != "" {
				command := catalogCommand
				if err == nil {
					catalogLoaded = time.Now()
				}
				catalogCommand = ""
				if command == "Ctrl-P" && err != nil {
					shortcutModel = false
					picker = nil
				}
				if err == nil || (!errors.Is(err, context.Canceled) && strings.HasPrefix(command, "/model ")) {
					applyCatalog(command)
					continue
				}
			}
			if childPickerOpen {
				redraw()
			} else if statusOffset >= 0 {
				statusOffset = drawStatus(statusOffset)
			} else if picker != nil {
				prefix = picker.prefix()
				t.drawPicker(picker, prefix)
			} else {
				t.draw(prefix, &input)
			}
		case ev := <-source:
			if done == nil && childFinished == nil {
				t.Agent.Workspace.SyncDirectories()
			}
			// Reset gestures before waiting for the paste payload, even if
			// the terminal sends an empty paste or stalls before the end.
			if ev.pasteStart {
				if exitExpired != nil || t.escapeHint != "" {
					disarmExit()
					disarmEscape()
					redraw()
				}
				continue
			}
			// Switch and paste as one event so a stale selection can never
			// send the text to a different conversation or a login field.
			if ev.agentID != "" {
				if !t.raw || loginPaste != nil {
					continue
				}
				focused := focusAgent(ev.agentID)
				if pager == nil {
					redraw()
				}
				if !focused || !ev.pasted || waiting != nil || picker != nil {
					continue
				}
				ev.agentID = ""
			}
			// Older gx versions required Enter after a numbered choice.
			// Consume a trailing Enter so it cannot confirm a second request.
			if (ev.key != 0 || ev.submit || ev.pasted) && !digitChoiceAt.IsZero() {
				// A fresh Enter read after the next question opened belongs to that question.
				newQuestion := waiting != nil && waiting.openedAt.After(digitChoiceAt) && ev.readAt.After(waiting.openedAt)
				readAt := ev.readAt
				if readAt.IsZero() {
					readAt = time.Now()
				}
				trailing := !newQuestion && readAt.Sub(digitChoiceAt) < 200*time.Millisecond && (ev.key == '\r' || ev.key == '\n')
				digitChoiceAt = time.Time{}
				if trailing {
					continue
				}
			}
			menu := input.approval
			if pager != nil {
				menu = nil
				if pager.agents != nil && pager.agents.showingApproval() {
					menu = pager.agents.approval.approval
				}
			}
			feedbackFocused := menu != nil && (pager != nil || len(input.text) == 0)
			// Decode terminal pastes before dispatch so every focused editor
			// handles them the same way as bracketed paste.
			if ev.wire != nil {
				if wireClipboard.timer == nil && !pasteEvents {
					continue
				}
				target := focusedPasteTarget(waiting, picker, loginPaste, workspacePicker != nil || statusOffset >= 0)
				if child := focusedChildDraft(); child != nil {
					target = pasteTarget{child: child}
				} else if pager != nil && menu == nil || waiting != nil && waiting.approval != nil && (!feedbackFocused || menu != waiting.approval) {
					target = pasteTarget{blocked: true}
				}
				result := wireClipboard.receiveAt(*ev.wire, target)
				if result.disableEvents {
					pasteEvents = false
					if err := t.writeClipboardControl("\x1b[?5522l"); err != nil {
						t.print("couldn't turn off paste events; restart gx if pastes stop working\n")
					}
				}
				if offer := result.offer; offer != nil && pasteEvents {
					terminalClipboardProven = true
					if target.blocked {
						t.print("this prompt doesn't take pasted text\n")
						continue
					}
					mime, request := offer.readRequest(target.child != nil || target == (pasteTarget{}))
					if mime == "" {
						if len(strings.Fields(string(offer.mimes))) == 0 {
							t.print("clipboard is empty\n")
						} else {
							t.print("the clipboard holds nothing gx can paste\n")
						}
						continue
					}
					wireClipboard.target = target
					wireClipboard.eventMIME = mime
					wireClipboard.wait(time.Minute)
					if err := t.writeClipboardControl(request); err != nil {
						wireClipboard.reset()
						t.print("failed to read clipboard paste; paste again\n")
					}
				}
				if target.child != nil {
					if result.notice != "" || result.image != nil || result.text != "" {
						applyChildClipboard(target.child, result)
					}
					continue
				}
				if result.notice != "" {
					t.print(result.notice + "\n")
				}
				if result.image != nil {
					attachClipboardImage(result.image)
					t.draw(prefix, &input)
				}
				if result.text == "" {
					continue
				}
				ev = inputEvent{pasted: true, line: result.text}
			}
			if feedbackFocused && menu.editFeedback(ev) {
				if wireClipboard.target.answer != nil && wireClipboard.target.answer != menu.feedbackDraft() {
					wireClipboard.abandon()
				}
				if ev.notice != "" {
					t.print(ev.notice + "\n")
				} else if draft := menu.drafts[menu.choices[menu.selected].answer]; draft != nil && draft.limitRejected {
					draft.limitRejected = false
					t.print(pasteLimitNotice + "\n")
				}
				redraw()
				continue
			}
			if menu != nil {
				if menu.decisionKey(ev) {
					redraw()
					continue
				}
				// Ctrl+C refuses just this operation. Escape interrupts the turn.
				if ev.key == 3 {
					ev = inputEvent{key: '\r'}
				}
			}
			if !ev.pasted && ev.key >= '1' && ev.key <= '9' {
				index := int(ev.key - '1')
				if menu != nil && index < len(menu.choices) && (pager != nil || len(input.text) == 0) {
					menu.selected = index
					ev = inputEvent{key: '\r'}
					digitChoiceAt = time.Now()
				}
			}
			if t.approvalScreenOpen && input.approval != nil && input.approval.scroll(ev.key) {
				t.drawApprovalScreen(&input)
				continue
			}
			if ev.click != nil {
				if pager != nil && pager.agents != nil {
					list := pager.agents
					if !list.browsing && !list.showingApproval() && (waiting == nil || !waiting.visibleIn(pager)) && pager.height > 2 {
						draft := list.draft()
						i := draft.visibleLast - (pager.height - ev.click.row)
						if i >= draft.visibleFirst && i <= draft.visibleLast && i < len(draft.rows) {
							draft.clickRow(draft.rows[i], ev.click.column, 2)
							pager.render(t, 0)
						}
					}
					continue
				}
				if t.raw && prefix == "gx> " && pager == nil && picker == nil && workspacePicker == nil && browser == nil && settingsMenu == nil && helpMenu == nil && statusOffset < 0 && !usage.open && waiting == nil && loginPaste == nil && len(input.rows) > 0 {
					if caret := t.queryCursor(events, &initialEvent); caret != nil && input.placeCursor(*ev.click, *caret) {
						t.draw(prefix, &input)
					}
				}
				continue
			}
			if ev.cursorReport != nil {
				continue
			}
			if (ev.key == wheelUp || ev.key == wheelDown) && (pager == nil || pager.agents != nil && pager.agents.browsing) {
				continue
			}
			if ev.key == pageUp || ev.key == pageDown || ev.key == selectPageUp || ev.key == selectPageDown {
				_, height, err := t.size()
				if err == nil {
					ev.pageRows = draftPageRows(height)
				}
			}
			if guardRecoveryEnter && ev.agentID == "" && (ev.key != 0 || ev.submit || ev.pasted) {
				guardRecoveryEnter = false
				if pager == nil && (waiting == nil || waiting.childRecoveryCard()) && picker == nil && (ev.key == 13 || ev.key == 10 || ev.submit && ev.line == "") {
					continue
				}
			}
			if ev.submit || ev.key == 13 {
				startupTick = nil
			}
			if waiting == nil && loginPaste != nil && !ev.eof && ev.wire == nil && ev.background == nil && ev.schemeLight == nil && !ev.deviceAttributes {
				if ev.key == 3 || ev.key == 4 || ev.key == 27 {
					cancel()
				} else {
					acceptLoginInput(ev)
				}
				continue
			}
			if cooked != nil && !ev.pasted && (ev.key == 26 || ev.chord == "ctrl+z") {
				clear := childRecords.update(nil, nil, nil) + clearTitle + clearProgramStatus
				if tab.progress {
					clear += clearProgress
				}
				if !monitor.rearm.IsZero() {
					clear += disableThemeReports
					monitor = themeMonitor{}
				}
				if err := t.suspend(inputFile.Fd(), &cooked, clear, pasteEvents, events, &initialEvent); err != nil {
					return err
				}
				if lastStatus == programDone || lastStatus == programError {
					settledStatus = programIdle
					screenStatus.settled = programIdle
				}
				lastStatus = ""
				tab = tabActivity{base: tab.base, progress: tab.progress}
				if pager != nil {
					pager.lastFrame = ""
				}
				redraw()
				continue
			}
			if ev.schemeLight != nil || ev.background != nil || ev.deviceAttributes {
				monitor.handle(t, ev)
				continue
			}
			bringChildren := true
			if waiting == nil && picker != nil && picker.forkQuestion > 0 && !ev.eof && ev.err == nil && ev.key != 3 {
				var answered bool
				bringChildren, answered = forkAnswer(ev)
				if !answered {
					continue
				}
				ev = inputEvent{submit: true}
			}
			if waiting == nil && picker != nil && picker.label == "Fork" && ev.editsForkDraft() {
				t.hide()
				picker = nil
				prefix = "gx> "
				t.draw(prefix, &input)
			}
			if t.compactionFeedback != "" && done == nil && picker == nil && pager == nil && workspacePicker == nil && statusOffset < 0 && !ev.pasted && ev.key == 27 {
				feedbackExpiry = nil
				t.compactionFeedback = ""
				t.draw(prefix, &input)
				continue
			}
			if ev.pasted && pager != nil && pager.agents != nil && pager.agents.browsing {
				list := pager.agents
				if waiting != nil {
					continue
				}
				list.browsing = false
				list.armedID, list.editKey, list.closeError = "", 0, ""
				list.search = composer{}
				if list.selected == t.Agent.Session.ID() {
					leaveAgentView()
				}
			}
			if !ev.eof && pager != nil && pager.agents != nil {
				list := pager.agents
				if list.showingUsage() && !ev.pasted && ev.key == 24 {
					list.closeUsage()
				}
				if list.showingUsage() && !list.showingApproval() {
					ev.key = ev.pickerKey()
					if close, refresh := usage.input(ev); close {
						list.closeUsage()
					} else if refresh {
						usage.refresh(turns, client, true)
					}
					pager.render(t, 0)
					continue
				}
				if childOperationID != "" && !ev.pasted && (ev.key == 3 || ev.key == 27) {
					cancel()
					continue
				}
				if !list.browsing && waiting.childRecoveryCard() && waiting.childID == list.selected && !ev.pasted {
					if ev.key == 27 || ev.key == 3 || ev.key == 13 && list.draft().expandedDraft() == "" {
						if ev.key == 13 {
							waiting.batch.selected[0] = 0
							waiting.response <- "answered"
						} else {
							waiting.response <- ""
						}
						dismissQuestion()
						list.notice = ""
						pager.render(t, 0)
						continue
					}
				}
				if list.showingApproval() && ev.key == 24 && !ev.pasted {
					list.input(ev)
					pager.render(t, 0)
					continue
				}
				if list.showingApproval() {
					if answer, ok := list.approvalInput(ev.key, t); ok {
						list.approval.response <- answer
						list.approval = nil
						waiting = nil
					}
					pager.render(t, 0)
					continue
				}
				var childShortcut string
				var childPreset map[string]any
				if !list.browsing && list.index(list.selected) > 0 {
					draft := list.draft()
					if list.help != nil {
						if !list.editHelp(ev) {
							pager.render(t, 0)
							continue
						}
						ev = inputEvent{key: '\r'}
					}
					if clipboard.child != nil {
						if ev.key == 3 {
							clipboard.stop()
							clipboardKeys = make(chan inputEvent, cap(clipboardKeys))
						} else {
							clipboardKeys <- ev
						}
						continue
					}
					if wireClipboard.target.child != nil && !wireClipboard.discarding && (ev.key == 24 || ev.key == 27 || ev.key == 3 || ev.key == '\r' || ev.key == 16) {
						wireClipboard.abandon()
					}
					if !ev.pasted && ev.key == 22 || ev.emptyPaste && runtime.GOOS == "darwin" && !remoteClipboard() {
						startClipboard(ev.emptyPaste)
						continue
					}
					draft.loadSkills = t.Agent.Workspace.SkillCatalog
					if action := shortcuts.Keys[ev.chord]; action != nil && !ev.pasted && draft.files == nil && draft.inline == nil && len(draft.slash.items) == 0 && wireClipboard.timer == nil {
						switch value := action.(type) {
						case string:
							childShortcut = list.childShortcut(value)
						case map[string]any:
							if waiting.childRecoveryCard() && waiting.childID == list.selected {
								list.notice = waiting.childRecoveryHint()
							} else {
								childShortcut, childPreset = "/model", value
							}
						}
						if childShortcut == "" {
							pager.render(t, 0)
							continue
						}
						ev = inputEvent{}
					}
					if !ev.pasted && (files.handleKey(draft, ev.pickerKey(), t.Agent.Workspace) ||
						draft.slashKey(ev.pickerKey()) || draft.inlineKey(ev.pickerKey())) {
						pager.render(t, 0)
						continue
					}
				}
				if (t.settingCheck.report != nil || modelCommandChild != nil && t.settingCheck.childReply != nil) && !list.browsing && !ev.pasted && (ev.key == 27 || ev.key == 3) {
					if ev.key == 3 || time.Now().Before(list.interruptDeadline) {
						list.interruptDeadline = time.Time{}
						t.settingCheck.cancel()
					} else {
						list.interruptDeadline = time.Now().Add(time.Second)
					}
					pager.render(t, 0)
					continue
				}
				if ev.key != 27 || ev.pasted {
					list.interruptDeadline = time.Time{}
				}
				if !ev.pasted && !list.browsing && (ev.key == 3 || ev.key == 27) {
					if working, _ := t.Agent.ChildScreenState(list.selected); working {
						if ev.key == 27 && !time.Now().Before(list.interruptDeadline) {
							list.interruptDeadline = time.Now().Add(time.Second)
						} else {
							list.interruptDeadline = time.Time{}
							if err := t.Agent.InterruptListedChild(list.selected); err != nil {
								list.notice = clean(err.Error())
							} else if directChildID == list.selected {
								list.notice = "Interrupting…"
							} else {
								list.notice = "Interrupted. What can gx do differently?"
							}
						}
						pager.render(t, 0)
						continue
					}
				}
				changeChildMode := func(mode string, save, reset bool) {
					row := list.rows[list.index(list.selected)].agent
					err := t.changeChildPermissionMode(row.ID, list.mode, mode, save, reset, func() string {
						if pager == nil || pager.agents != list || list.browsing {
							return ""
						}
						list.refresh(t)
						if list.selected != row.ID {
							return ""
						}
						return list.mode
					}, func(message string) { list.notice = clean(message) })
					if err != nil {
						list.notice = clean(err.Error())
					}
				}
				if !list.browsing && !ev.pasted && ev.key == backTab {
					changeChildMode(nextPermissionMode(list.mode, 1), true, false)
					pager.render(t, 0)
					continue
				}
				if submission, handled := list.editChild(ev, t.launchDirectory(), childShortcut); handled {
					if submission == nil {
						files.update(list.draft(), t.Agent.Workspace)
					}
					if submission != nil {
						prompt := submission.Content
						if slashNameEndsAtNewline(prompt) {
							list.draft().clear()
							list.notice = "Unknown command. Try /help."
							pager.render(t, 0)
							continue
						}
						if childOperationID != "" {
							list.notice = childOperationNotice
							pager.render(t, 0)
							continue
						}
						switch firstCommand(prompt) {
						case "/quit", "/exit":
							if len(strings.Fields(prompt)) != 1 {
								list.notice = "usage: " + firstCommand(prompt)
							} else if done != nil && !workingTurn || modelCommandDone != nil {
								list.notice = "Wait for the current operation to finish."
							} else {
								closeTurns(agent.ErrUserQuit)
								return nil
							}
							pager.render(t, 0)
							continue
						case "/paste":
							rememberInput(list.draft(), prompt)
							if len(strings.Fields(prompt)) != 1 {
								list.notice = "usage: /paste"
							} else {
								startClipboard(true)
							}
							pager.render(t, 0)
							continue
						case "/image", "/images":
							rememberInput(list.draft(), prompt)
							list.notice = t.imageCommand(prompt, &list.draft().childImages)
							pager.render(t, 0)
							continue
						case "/copy":
							row := list.rows[list.index(list.selected)].agent
							replies, valid := list.draft().checkCopySnapshot()
							if valid {
								if replies == nil {
									_, replies = row.CopyReplies()
								}
								rememberInput(list.draft(), prompt)
								target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(prompt), "/copy"))
								list.notice = copyReplyNotice(target, replies)
							}
							pager.render(t, 0)
							continue
						case "/rename":
							row := list.rows[list.index(list.selected)].agent
							rememberInput(list.draft(), prompt)
							err := t.Agent.WithChildSettings(row, done != nil, true, func(child *agent.Agent) error {
								list.notice = renameNotice(child.Session, prompt)
								return nil
							})
							if err != nil {
								list.notice = clean(err.Error())
							}
							pager.render(t, 0)
							continue
						case "/help", "/version", "/status", "/stats", "/usage":
							if childShortcut == "" {
								rememberInput(list.draft(), prompt)
							}
							switch name := firstCommand(prompt); {
							case len(strings.Fields(prompt)) > 1:
								list.notice = "usage: " + name
							case name == "/help":
								list.help = openCommandHelp(t.ModCommand != nil, list.draft().hasUnsentDraft())
							case name == "/version":
								list.notice = "gx " + cmp.Or(t.Version, terminalBuild())
							case name == "/usage":
								if client == nil {
									list.notice = "Usage is not available in this host."
								} else {
									usage.refresh(turns, client, false)
									list.usage = &usage
									list.notice = ""
								}
							case name == "/stats":
								list.notice = t.renderStatsLine()
							default:
								row := list.rows[list.index(list.selected)].agent
								list.notice = clean(fmt.Sprintf("Status · %s · %s · %s · %s · %s", row.Name, row.State, cmp.Or(list.childModelStatus(), "default model"), list.mode, row.ID))
							}
							pager.render(t, 0)
							continue
						case "/trace":
							rememberInput(list.draft(), prompt)
							if strings.TrimSpace(prompt) == "/trace" {
								list.notice = "Preparing trace…"
								pager.render(t, 0)
								list.notice = t.createTrace(turns)
							} else {
								list.notice = "usage: /trace"
							}
							pager.render(t, 0)
							continue
						case "/compact", "/undo":
							undo := firstCommand(prompt) == "/undo"
							rememberInput(list.draft(), prompt)
							switch {
							case len(strings.Fields(prompt)) != 1:
								list.notice = "usage: " + firstCommand(prompt)
							case done != nil || modelCommandDone != nil:
								list.notice = "Wait for the current operation to finish."
							default:
								row := list.rows[list.index(list.selected)].agent
								ctx, stop := context.WithCancel(turns)
								cancel = stop
								done = make(chan error, 1)
								manualCompaction = !undo
								compacted = false
								childOperationID = row.ID
								childOperationNotice = "Compacting…"
								if undo {
									childOperationNotice = "Undoing…"
								}
								list.notice = childOperationNotice
								go func(result chan error) {
									result <- t.Agent.WithIdleChild(row, false, func(child *agent.Agent) error {
										if undo {
											undoResult = undoNotice(ctx, child)
											return nil
										}
										var err error
										compacted, err = child.Compact(ctx, "")
										return err
									})
								}(done)
							}
							pager.render(t, 0)
							continue
						}
						if firstCommand(prompt) == "/agents" {
							rememberInput(list.draft(), prompt)
							if strings.TrimSpace(prompt) != "/agents" {
								list.notice = "usage: /agents"
							} else if t.instance != nil {
								if err := t.instance.command("/agents", ""); err != nil {
									list.notice = clean(err.Error())
								}
							} else {
								list.input(inputEvent{key: 24})
							}
							pager.render(t, 0)
							continue
						}
						if list.permissionCommand(prompt, changeChildMode) {
							rememberInput(list.draft(), prompt)
							pager.render(t, 0)
							continue
						}
						row := list.rows[list.index(list.selected)].agent
						fields := strings.Fields(prompt)
						if len(fields) > 0 && (fields[0] == "/model" || fields[0] == "/effort" || isSpeedCommand(fields[0])) {
							switch {
							case fields[0] == "/model" && len(fields) > 4:
								list.notice = "Usage: /model [id [effort [normal|fast|ultrafast]]]"
							case fields[0] == "/model" && waiting.childRecoveryCard() && waiting.childID == row.ID:
								if !slices.Contains(waiting.batch.recoveryActions, changeRequestModel) {
									list.notice = waiting.childRecoveryHint()
									break
								}
								if ev.key != 16 && childShortcut == "" {
									rememberInput(list.draft(), prompt)
								}
								waiting.response <- prompt
								dismissQuestion()
								list.notice = ""
							case modelCommandDone != nil:
								list.notice = "A model selection is already open."
							default:
								command := fields[0]
								query := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(prompt), command))
								if ev.key == 20 {
									command = "Ctrl-T"
								} else if ev.key != 16 && childShortcut == "" {
									rememberInput(list.draft(), prompt)
								}
								startChildModelCommand(list, row, command, query, childPreset)
							}
							pager.render(t, 0)
							continue
						}
						if list.localSlashCommand(prompt, t.Agent.Workspace.SlashSkill) {
							pager.render(t, 0)
							continue
						}
						confirm := func(ctx context.Context, p agent.ApprovalPrompt) (string, error) {
							p.AgentName = row.Name
							menu := toolApprovalMenu(p)
							return t.awaitQuestion(question{childID: row.ID, ctx: ctx, approval: menu, text: "Request from " + row.Name + "\n" + p.Text, status: menu.permissionStatus(p.Label), response: make(chan string, 1)})
						}
						if done != nil {
							if err := t.Agent.SubmitChildPrompt(turnCtx, row, *submission, confirm); err != nil {
								list.notice = clean(err.Error())
							} else {
								rememberInput(list.draft(), prompt)
								list.draft().childImages = nil
								list.notice = "Sent to " + row.Name
							}
							pager.render(t, 0)
							continue
						}
						list.draft().childImages = nil
						rememberInput(list.draft(), prompt)
						ctx := startTurnContext()
						done = make(chan error, 1)
						directChildID = row.ID
						initialMainTurns = t.Agent.Session.TurnCount()
						workingTurn = true
						t.startTurnClock()
						completion := make(chan error, 1)
						childFinished = completion
						directErr = nil
						list.notice = "Working…"
						if pagerTimer == nil {
							pagerTimer = time.NewTicker(150 * time.Millisecond)
							pagerTick = pagerTimer.C
						}
						go func(result chan error) {
							result <- t.Agent.RunInteractiveChild(ctx, ctx, row, *submission, confirm, func(err error) { completion <- err })
						}(done)
					}
					pager.render(t, 0)
					continue
				}
				if list.closeKey(ev.key, func(row session.LiveAgent) error {
					_, err := closeOrQueue(row, func(err error) {
						if err != nil {
							list.closeError = clean(err.Error())
						}
					})
					return err
				}) {
					pager.render(t, 0)
					continue
				}
				wasBrowsing := list.browsing
				backToMain := list.input(ev)
				onWaitingAgent := wasBrowsing && !list.browsing && list.approval == nil && waiting != nil && waiting.childID == list.selected
				if onWaitingAgent && waiting.childRecoveryCard() {
					list.notice = waiting.childRecoveryHint()
					onWaitingAgent = false
				}
				if backToMain || onWaitingAgent {
					leaveAgentView()
				} else {
					k := ev.key
					if wasBrowsing || list.browsing {
						k = 0
					}
					pager.render(t, k)
				}
				continue
			}
			if !ev.eof && pager != nil {
				if ev.key == 15 || ev.key == 27 || ev.key == 3 {
					closePager()
					if waiting.childRecoveryCard() {
						t.drawQuestion(waiting.batch)
					} else {
						t.draw(prefix, &input)
					}
				} else if ev.key != 0 {
					pager.render(t, ev.key)
				}
				continue
			}
			if t.raw && ev.key == 24 && !ev.pasted && (shortcutModel || picker != nil) && len(t.Agent.Session.OpenChildNames()) > 0 {
				dismissForAgents()
			}
			if usage.open && ev.key == 24 && !ev.pasted && len(t.Agent.Session.OpenChildNames()) > 0 {
				usage.close()
				statusOffset = -1
				t.hide()
			}
			agentShortcut := ev.key == 24 || ev.key == down && len(input.text) == 0 && input.index == len(input.history) && len(t.images) == 0
			if t.raw && t.instance != nil && agentShortcut && !ev.pasted && picker == nil && workspacePicker == nil && statusOffset < 0 && waiting == nil && input.files == nil && !usage.open {
				if _, count := t.instance.position(); count > 1 {
					_ = t.instance.command("/agents", "")
					continue
				}
			}
			if t.raw && agentShortcut && !ev.pasted && (waiting == nil || ev.key == 24) && picker == nil && workspacePicker == nil && statusOffset < 0 && catalogCommand == "" && input.files == nil && !usage.open && len(t.Agent.Session.OpenChildNames()) > 0 {
				list := &agentList{history: &recall, drafts: childDrafts, browsing: true, selected: t.Agent.Session.ID(), origin: t.Agent.Session.ID()}
				pager = &transcriptPager{agents: list, follow: true, color: t.colorEnabled(), palette: t.currentPalette(t.colorEnabled())}
				disarmExit()
				disarmEscape()
				clipboard.stop()
				wireClipboard.abandon()
				t.openViewer(true)
				pager.render(t, 0)
				if done != nil {
					pagerTimer = time.NewTicker(400 * time.Millisecond)
					pagerTick = pagerTimer.C
				}
				continue
			}
			if t.raw && ev.key == 15 && !ev.pasted && (waiting == nil || waiting.childRecoveryCard()) && picker == nil && workspacePicker == nil && statusOffset < 0 && catalogCommand == "" {
				disarmExit()
				disarmEscape()
				clipboard.stop()
				wireClipboard.abandon()
				pager = &transcriptPager{follow: true, color: t.colorEnabled(), palette: t.currentPalette(t.colorEnabled())}
				t.openTranscript()
				pager.render(t, 0)
				if done != nil {
					pagerTimer = time.NewTicker(150 * time.Millisecond)
					pagerTick = pagerTimer.C
				}
				continue
			}
			if ev.key != 27 && t.escapeHint != "" {
				disarmEscape()
				t.draw(prefix, &input)
			}
			if t.settingCheck.answer != nil && !ev.pasted && (ev.key == 27 || ev.key == 3) {
				if ev.key == 3 || confirmEscape("esc again to interrupt", time.Second) {
					t.settingCheck.cancel()
				}
				if settingsMenu != nil {
					t.drawSettings(settingsMenu, historyEnabled)
				} else {
					t.draw(prefix, &input)
				}
				continue
			}
			shortcutCommand := false
			action := shortcuts.Keys[ev.chord]
			composerFocused := waiting == nil && picker == nil && workspacePicker == nil && statusOffset < 0 && !usage.open &&
				input.files == nil && input.inline == nil && len(input.slash.items) == 0 && len(input.workspaceActions) == 0
			command, _ := action.(string)
			effortShortcut := strings.HasPrefix(command, "/effort ")
			_, modelPreset := action.(map[string]any)
			turnShortcut := modelPreset || command == "/model" || effortShortcut || isSpeedCommand(command) || profile.ShortcutCommandRoute(command) == profile.ShortcutPreview || slices.Contains([]string{"/help", "/status", "/permissions", "/stats", "/usage", "/version"}, command)
			canDispatch := client != nil && clipboard.result == nil && wireClipboard.timer == nil && (done == nil || workingTurn && turnShortcut)
			if action != nil && composerFocused && canDispatch {
				disarmExit()
				disarmEscape()
				switch action := action.(type) {
				case map[string]any:
					if action["provider"] != client.Protocol || client.Connection != nil {
						t.print("Shortcut requires provider " + action["provider"].(string) + ".\n")
						t.draw(prefix, &input)
						continue
					}
					preset = action
					if catalog == nil || time.Since(catalogLoaded) >= 5*time.Second {
						loadCatalog("preset")
					} else {
						applyCatalog("preset")
					}
					continue
				case string:
					switch profile.ShortcutCommandRoute(action) {
					case profile.ShortcutCatalog:
						ev = inputEvent{key: 16}
					case profile.ShortcutRun:
						if action == "/version" || action == "/stats" {
							t.command(action)
							t.draw(prefix, &input)
							continue
						}
						shortcutCommand = true
						ev = inputEvent{line: action, submit: true}
					case profile.ShortcutPreview:
						if len(input.text) > 0 || len(t.images) > 0 || input.draft.visible != "" {
							t.print("Clear the draft to use this shortcut.\n")
						} else {
							input.set(action)
						}
						t.draw(prefix, &input)
						continue
					default:
						t.print("This command is unavailable from shortcuts.\n")
						t.draw(prefix, &input)
						continue
					}
				}
			}
			if ev.ignoredKey {
				if exitExpired != nil {
					disarmExit()
					t.draw(prefix, &input)
				}
				continue
			}
			if wireClipboard.timer != nil && !wireClipboard.discarding && (ev.submit || ev.key == 3 || ev.key == 4 || ev.key == 16 || ev.key == '\r' || ev.key == '\n') {
				wireClipboard.abandon()
			}
			if clipboard.result != nil {
				if ev.eof || ev.key == 3 {
					clipboard.stop()
					clipboardKeys = make(chan inputEvent, cap(clipboardKeys))
				} else {
					clipboardKeys <- ev
					continue
				}
			}
			if ev.emptyPaste {
				if runtime.GOOS == "darwin" && !remoteClipboard() && waiting == nil && picker == nil && workspacePicker == nil && statusOffset < 0 {
					startClipboard(true)
				}
				continue
			}
			if ev.key == 22 && waiting == nil && picker == nil && workspacePicker == nil && statusOffset < 0 {
				disarmExit()
				startClipboard(false)
				continue
			}
			if ev.notice != "" {
				t.print(ev.notice + "\n")
			}
			if ev.pasteSuffixDropped {
				t.print("Input that arrived right after the paste was ignored.\n")
			}
			if ev.notice != "" || ev.pasteSuffixDropped && ev.line == "" {
				continue
			}
			if ev.key != 3 && exitExpired != nil {
				disarmExit()
			}
			if ev.eof {
				if t.Host != nil {
					closeTurns(agent.ErrSessionClosing)
					return ev.err
				}
				if t.raw && (ev.err == nil || errors.Is(ev.err, syscall.EIO) && !term.IsTerminal(inputFile.Fd())) {
					closeTurns(agent.ErrSessionClosing)
					return exitHangup()
				}
				return ev.err
			}
			if waiting != nil && waiting.batch == nil && waiting.modelPicker == nil && ev.pickerKey() != ev.key {
				continue
			}
			if waiting != nil && waiting.modelPicker != nil || waiting == nil && (picker != nil || settingsMenu != nil || browser != nil || helpMenu != nil || usage.open) {
				ev.key = ev.pickerKey()
			}
			if waiting != nil && waiting.modelPicker != nil {
				p := waiting.modelPicker
				if ev.key == 16 && !ev.pasted && p.label == "Effort" && modelCommandChild != nil && waiting.childID == modelCommandChild.ID {
					// Discard the effort search before opening the child's model
					// catalog. The saved drafts for both screens stay untouched.
					row := *modelCommandChild
					waiting.response <- ""
					dismissQuestion()
					stopModelCommand()
					if focusAgent(row.ID) {
						startChildModelCommand(pager.agents, row, "/model", "", nil)
						pager.render(t, 0)
					} else {
						redraw()
					}
					continue
				}
				if ev.key == 20 && !ev.pasted && p.label == "Effort" {
					p.items = p.all
					p.selected = p.nextEffortIndex()
					ev = inputEvent{key: '\r'}
				}
				if ev.key == left && p.previous != nil {
					waiting.modelPicker = p.previous
					t.hide()
					p.previous.showRows(t)
					t.drawPicker(p.previous, p.previous.prefix())
					continue
				}
				if ev.key == right && p.label != "Model" {
					ev.key = '\r'
				}
				if ev.key != 27 && ev.key != 3 && ev.key != 4 {
					done, err := p.input(ev)
					if err != nil {
						t.print(err.Error() + "\n")
					}
					if !done {
						t.drawPicker(p, p.prefix())
						continue
					}
					if next := waiting.advanceModel(p); next != nil {
						waiting.modelPicker = next
						t.drawPicker(next, next.prefix())
						continue
					}
					waiting.submitModel(waiting.response)
				} else {
					waiting.response <- ""
				}
				if waiting.returnChild != "" {
					initialEvent <- inputEvent{agentID: waiting.returnChild}
				}
				dismissQuestion()
				t.draw(prefix, &input)
				continue
			}
			if waiting != nil && waiting.batch != nil {
				batch := waiting.batch
				before := batch.current
				complete, cancelled := batch.input(ev)
				if wireClipboard.target.answer != nil && (complete || wireClipboard.target != focusedPasteTarget(waiting, nil, nil, false)) {
					wireClipboard.abandon()
				}

				if complete {
					if cancelled && batch.cancelTurnOnDismiss && cancelTurn != nil {
						// Cancel before releasing the question so the agent cannot
						// make another provider request with a dismissed answer.
						questionInterrupted = true
						dismissQuestion()
						cancelFromInput()
						continue
					}
					if len(batch.recoveryActions) > 0 {
						guardRecoveryEnter = waiting.childRecoveryCard()
						if !cancelled {
							switch batch.recoveryActions[batch.selected[0]] {
							case changeRequestModel:
								if batch.retryOnSwitch && client != nil {
									recoveryPicker, beforeRecovery = waiting, t.modelCommits
									dismissQuestion()
									openModelCatalog()
									continue
								}
							case openWaitingChild:
								initialEvent <- inputEvent{agentID: waiting.childID}
								continue
							case stopWaitingChild:
								for _, row := range t.Agent.Session.AgentRoster() {
									if row.ID == waiting.childID {
										report := func(err error) {
											if err != nil {
												t.print(clean(err.Error()) + "\n")
											}
										}
										_, err := closeOrQueue(row, report)
										report(err)
										break
									}
								}
								continue
							}
						}
					}
					if waiting.showOnParent && waiting.childID != "" {
						if !cancelled && len(batch.recoveryActions) > 0 && batch.recoveryActions[batch.selected[0]] == changeRequestModel {
							recoveryOwner, recoveryDone = waiting.childID, waiting.ctx.Done()
						} else if waiting.childID == recoveryOwner {
							recoveryOwner, recoveryDone = "", nil
						}
					}
					if cancelled {
						waiting.response <- ""
					} else {
						waiting.response <- "answered"
					}
					dismissQuestion()
					if picker != nil || loginPaste != nil {
						redraw()
					}
				} else {
					if batch.current != before {
						waiting.status = batch.status()
					}
					t.drawQuestion(batch)
				}
				continue
			}
			if workspacePicker != nil {
				switch ev.key {
				case up, 11:
					workspacePicker.move(-1)
				case down, 10:
					workspacePicker.move(1)
				case 3, 4, 27:
					workspacePicker = nil
				case '\r':
					command := workspacePicker.rows[workspacePicker.selected].command
					input.set(command)
					if string(input.text) != command || strings.TrimRightFunc(command, unicode.IsSpace) != command && command != "/workspace add " {
						input.clear()
						t.print("Use gx workspace remove in your shell for paths with control characters or trailing whitespace.\n")
					}
					workspacePicker = nil
				}
				t.hide()
				if workspacePicker != nil {
					t.drawWorkspaceMenu(workspacePicker)
				} else {
					t.draw(prefix, &input)
				}
				continue
			}
			if usage.open {
				close, refresh := usage.input(ev)
				if close {
					usage.close()
					statusOffset = -1
					t.hide()
					t.draw(prefix, &input)
				} else {
					if refresh {
						usage.refresh(turns, client, true)
					}
					t.drawUsage(&usage)
				}
				continue
			}
			if settingsMenu != nil {
				if settingsMenu.picker != nil {
					t.settingsModelInput(settingsMenu, client, ev)
					t.drawSettings(settingsMenu, historyEnabled)
					continue
				}
				close, key := settingsMenu.input(ev)
				if close {
					if catalogCommand == "settings" {
						cancel()
						catalogCommand = ""
					}
					settingsMenu = nil
					statusOffset = -1
					t.hide()
					t.draw(prefix, &input)
					continue
				}
				rows := settingsMenu.rows()
				if len(rows) > 0 && needsModelCatalog(rows[settingsMenu.selected].key) && !settingsMenu.attempted && client != nil && done == nil {
					settingsMenu.attempted = true
					loadCatalog("settings")
				}
				if needsModelCatalog(key) || key == "permission_mode" || key == "sound_level" {
					delta := 1
					if ev.key == left {
						delta = -1
					}
					change := settingChange{key, delta}
					if needsModelCatalog(key) && catalogCommand == "settings" {
						settingsMenu.pending = append(settingsMenu.pending, change)
					} else if err := t.changeAgentSetting(settingsMenu, change); err != nil {
						t.print(err.Error() + "\n")
					}
				} else if key != "" {
					var err error
					if key == "history" {
						v := !historyEnabled
						err = t.changeSetting("settings", "prompt_history", onOff(historyEnabled), onOff(v), "setting", func() error {
							if _, err := profile.SetPromptHistory(t.Storage, &v); err != nil {
								return err
							}
							historyEnabled = v
							if v && !historyLoaded {
								loadHistory()
							}
							return nil
						})
					} else if key == profile.RexSessionRename || key == profile.SessionTitles || key == profile.MessageBackground || key == profile.SlashMenuCategories || key == profile.CollapseToolCalls {
						setting := &t.rexSessionRename
						if key == profile.SessionTitles {
							setting = &t.sessionTitles
						} else if key == profile.MessageBackground {
							setting = &t.messageBackground
						} else if key == profile.SlashMenuCategories {
							setting = &t.slashMenuCategories
						} else if key == profile.CollapseToolCalls {
							setting = &t.collapseTools
						}
						v := !*setting
						err = t.changeSetting("settings", key, onOff(*setting), onOff(v), "setting", func() error {
							if _, err := profile.SetJSONBoolSetting(t.Storage, key, &v); err != nil {
								return err
							}
							if key == profile.MessageBackground {
								t.mu.Lock()
								t.messageBackground = v
								if t.raw && t.display.width > 0 && t.display.height > 1 {
									t.repaintTranscriptLocked(t.display.width, t.display.height, strings.Count(t.frame, "\n")+1, nil)
								}
								t.mu.Unlock()
							} else {
								*setting = v
							}
							return nil
						})
					} else {
						err = t.toggleStatusItem(key, false)
					}
					if err != nil {
						t.print(err.Error() + "\n")
					}
				}
				t.drawSettings(settingsMenu, historyEnabled)
				continue
			}
			if browser != nil {
				if browser.confirm == "" {
					filter := &browser.listFilter
					if browser.open != nil {
						filter = &browser.toolFilter
					}
					ev.key = ev.queryKey(len(filter.text) == 0)
				}
				switch ev.key {
				case 3, 4, 27:
					if inspecting != nil {
						cancel()
					}
					if ev.key == 3 || browser.back() {
						browser = nil
						statusOffset = -1
						t.hide()
						t.draw(prefix, &input)
						continue
					}
				case '\r', '\n':
					if done != nil {
						continue
					}
					if !browser.update(input.loadServers()) {
						break
					}
					browser.enter(t, turns, input.loadServers, startInspection, func(verb string, selected mcp.ServerCompletion) {
						authMenu, browser = browser, nil
						statusOffset = -1
						t.hide()
						startMCPCommand([]string{verb, selected.Name}, &selected)
					})
					if browser == nil {
						continue
					}
				default:
					browser.edit(ev, input.loadServers)
				}
				t.drawMCPMenu(browser)
				continue
			}
			if helpMenu != nil {
				switch ev.queryKey(len(helpMenu.query.text) == 0) {
				case 3, 27:
					helpMenu = nil
					statusOffset = -1
					t.hide()
					t.draw(prefix, &input)
					continue
				case '\r', '\n':
					p := helpMenu
					name, stage := p.selection()
					if !p.overDraft && name == "" {
						continue
					}
					helpMenu = nil
					statusOffset = -1
					t.hide()
					if p.overDraft {
						t.print("Help kept your draft. Open help with an empty composer to run a command.\n")
						t.draw(prefix, &input)
						continue
					}
					if stage {
						input.set(name + " ")
						input.slash.update(&input)
						input.updateWorkspaceActions()
						t.draw(prefix, &input)
						continue
					}
					ev = inputEvent{line: name, submit: true}
				default:
					helpMenu.edit(ev)
					t.drawHelp(helpMenu)
					continue
				}
			}
			if statusOffset >= 0 {
				switch ev.key {
				case up, down, pageUp, pageDown:
					statusOffset = drawStatus(statusOffset + verticalDelta(ev.key, ev.pageRows))
				case 3, 27, '\n', '\r':
					statusOffset = -1
					usage.close()
					t.hide()
					t.draw(prefix, &input)
				}
				continue
			}
			if ev.key == openAllSessions && !ev.pasted {
				if waiting != nil || catalogCommand != "" || picker != nil && (picker.previous != nil || picker.label != "Resume" && picker.label != "Effort") {
					continue
				}
				t.hide()
				if picker != nil && picker.label == "Effort" {
					picker = nil
					prefix = "gx> "
				}
				switch {
				case input.hasUnsentDraft() || len(t.images) > 0 || picker != nil && picker.query != "":
					t.print("Submit or clear the draft before switching sessions.\n")
				case done != nil:
					t.print("Resume is unavailable until the response finishes.\n")
				default:
					picker = t.openResumePicker(true, &resumeCatalog)
					prefix = "gx> "
				}
				if picker != nil {
					prefix = picker.prefix()
					t.drawPicker(picker, prefix)
				} else {
					t.draw(prefix, &input)
				}
				continue
			}
			if ev.key == 16 && !ev.pasted {
				if shortcutModel || picker != nil && picker.label == "Model" {
					interrupt()
				} else if waiting == nil && (done == nil || workingTurn) && client != nil && (picker == nil || picker.label == "Effort") {
					openModelCatalog()
				}
				continue
			}
			if ev.key == 20 && (done == nil || workingTurn) && waiting == nil && client != nil && (picker == nil || picker.label == "Effort") && (composerFocused || picker != nil) {
				t.hide()
				if (client.Protocol == "codex" || client.Protocol == "gateway" || client.Protocol == "grok" || (client.Protocol == "copilot" || client.Protocol == "anthropic") || client.Connection != nil) && catalog == nil {
					loadCatalog("Ctrl-T")
				} else {
					applyCatalog("Ctrl-T")
				}
				continue
			}
			if picker != nil {
				if ev.key == 27 && opening.owner == picker {
					opening.stop()
					redraw()
					continue
				}
				if picker.editsQuery() && picker.label != "Effort" && !shortcutModel {
					ev.key = ev.queryKey(picker.query == "")
				}
				if ev.key == 3 || ev.key == 4 || ev.key == 27 || shortcutModel && ev.key == 21 && picker.previous != nil {
					interrupt()
					continue
				}
				if ev.key == left && picker.previous != nil {
					t.hide()
					picker = picker.previous
					prefix = picker.prefix()
					picker.showRows(t)
					t.drawPicker(picker, prefix)
					continue
				}
				if ev.key == right && picker.previous != nil && picker.label != "Model" {
					ev.key = '\r'
				}
				previousCount := len(picker.items)
				previousQuery := picker.query
				previousSkillSource := picker.skillSource
				previousModelTab := picker.modelTab
				choose, err := picker.input(ev)
				t.hide()
				if err != nil {
					t.print(err.Error() + "\n")
				}
				if !choose {
					scopeChanged := picker.label == "Resume" && (ev.key == '\t' || ev.key == backTab) && !ev.pasted
					if scopeChanged {
						scope := "Current workspace"
						if picker.allWorkspaces {
							scope = "All workspaces"
						}
						t.print(scope + "\n")
					}
					if !t.raw && (previousCount != len(picker.items) || scopeChanged || previousQuery != picker.query || previousSkillSource != picker.skillSource || previousModelTab != picker.modelTab) {
						picker.showRows(t)
					}
					prefix = picker.prefix()
					t.drawPicker(picker, prefix)
					continue
				}
				if picker.label == welcomeLabel {
					id := picker.items[picker.selected].id
					picker, prefix = nil, "gx> "
					switch id {
					case "gateway":
						startSwitch("gateway", true, "fx_login")
					case "gateway-key":
						startSwitch("gateway", true, "stored_key")
					case "gemini-key":
						startSwitch("google", true, profile.GeminiAPIKey)
					default:
						startSwitch(id, true, "")
					}
					continue
				}
				if picker.label == "Skills" {
					selected := picker.items[picker.selected].skill
					input.set("$" + selected.Name + " ")
					input.bound = []boundSkill{{skill: *selected, ownsSpace: true}}
					input.autoSpaceCursor = input.cursor
					picker = nil
					prefix = "gx> "
					if !t.raw {
						t.print("Draft: " + string(input.text) + "\n")
					}
					t.draw(prefix, &input)
					continue
				}
				if picker.label == "Team" {
					id := picker.items[picker.selected].id
					refused := false
					for _, row := range teamChoices.Teams {
						if row.ID == id && row.Refused() {
							t.print(row.Slug + ": " + row.AccessLabel() + "\n")
							refused = true
							break
						}
					}
					if refused {
						t.drawPicker(picker, prefix)
						continue
					}
					picker = nil
					prefix = "gx> "
					startTeams(id, false)
					continue
				}
				if picker.label == "Google credential" {
					source := picker.items[picker.selected].id
					picker = nil
					prefix = "gx> "
					switch source {
					case "google_login":
						startSwitch("google", true, "")
					case "gemini_setup":
						startSwitch("google", true, profile.GeminiAPIKey)
					default:
						startSwitch("google", false, source)
					}
					continue
				}
				if picker.label == "Provider" {
					login := picker.login
					target := picker.items[picker.selected].id
					picker = nil
					prefix = "gx> "
					chooseProvider(target, login, true)
					continue
				}
				if picker.label == "Effort" {
					t.showEffort(picker.items[picker.selected].id)
					picker = nil
					prefix = "gx> "
					t.draw(prefix, &input)
					continue
				}
				if picker.label == "Model" || picker.previous != nil {
					picker = t.advanceModelPicker(picker, client)
					if picker == nil {
						shortcutModel = false
					}
					if picker != nil {
						prefix = picker.prefix()
						t.drawPicker(picker, prefix)
					} else {
						prefix = "gx> "
						t.draw(prefix, &input)
					}
					continue
				}
				priorSession := t.Agent.Session
				isFork := picker.label == "Fork"
				var draft model.Message
				if isFork {
					if picker.forkQuestion == 0 {
						picker.forkQuestion = t.Agent.Session.ForkChildCount(picker.selected)
						if picker.forkQuestion > 0 {
							prefix = picker.prefix()
							t.drawPicker(picker, prefix)
							continue
						}
					}
					draft, err = t.forkBefore(picker.selected, bringChildren)
				} else {
					id := picker.items[picker.selected].id
					if t.raw && id != t.Agent.Session.ID() {
						storage, repo := t.Storage, t.launchDirectory()
						opening.start(picker, id, func() (*session.Session, error) {
							return session.OpenID(storage, repo, id)
						})
						t.drawPicker(picker, prefix)
						continue
					}
					err = t.resume(id)
					if err != nil {
						picker.resumeFailure = resumeFailureText(err)
						if !t.raw {
							t.print(picker.resumeFailure + "\n")
						}
						t.drawPicker(picker, prefix)
						continue
					}
				}
				picker = nil
				prefix = "gx> "
				if err != nil {
					t.print(err.Error() + "\n")
				} else {
					input.clear()
					if priorSession != t.Agent.Session {
						input.killed = killedText{}
					}
					t.images = input.restoreMessage(draft)
					if !t.raw && isFork {
						t.print("Draft (Enter sends, or type a replacement): " + draft.Content + "\n")
					}
				}
				t.draw(prefix, &input)
				continue
			}
			line := ev.line
			directLine := ev.submit && line != ""
			if ev.submit && line == "" && len(input.text) > 0 {
				line = input.expandedDraft()
			}
			if t.raw && done == nil && waiting == nil && !ev.pasted && !ev.submit && ev.key == ' ' && input.atKeyMethod() {
				line, ev.submit = string(input.text), true
			}
			if !ev.submit {
				if m := input.approval; m != nil && len(input.text) == 0 && !ev.pasted && m.moveChoice(ev.key) {
					t.draw(prefix, &input)
					continue
				}
				if waiting == nil && !ev.pasted {
					if files.handleKey(&input, ev.pickerKey(), t.Agent.Workspace) {
						t.draw(prefix, &input)
						continue
					}
				}
				if t.raw && done == nil && waiting == nil && !ev.pasted {
					ev.key = input.providerArrow(ev.key)
				}
				if waiting == nil && !ev.pasted && (input.slashKey(ev.pickerKey()) || input.workspaceActionKey(ev.pickerKey()) || input.inlineKey(ev.pickerKey())) {
					t.draw(prefix, &input)
					continue
				}
				if workingTurn && waiting == nil && ev.key == up && !ev.pasted && len(input.text) == 0 && len(t.images) == 0 {
					draft, err := t.Agent.Session.RetractSteering()
					if err != nil {
						t.print(err.Error() + "\n")
						continue
					}
					if draft != nil {
						t.images = input.restoreMessage(*draft)
						t.draw(prefix, &input)
						continue
					}
				}
				if waiting == nil {
					ev.key = input.draftKey(ev.key)
				}
				switch ev.key {
				case '\t':
					if t.raw && waiting == nil && !ev.pasted {
						continue
					}
				case backTab:
					if !ev.pasted && waiting == nil {
						next := nextPermissionMode(t.Agent.PermissionMode(), 1)
						if err := t.changePermissionMode(next, permissionChange{save: true, announce: true}); err != nil {
							t.print(err.Error() + "\n")
						}
						t.draw(prefix, &input)
					}
					continue
				case 27:
					switch {
					case cancelScheduledCompaction():
						continue
					case waiting != nil || manualCompaction:
						interrupt()
					case workingTurn || hookRunning:
						if confirmEscape("esc again to interrupt", time.Second) {
							t.hide()
							if t.raw && t.showCompactionStopping() {
								cancelFromInput()
								continue
							}
							cancelFromInput()
						}
						t.draw(prefix, &input)
					case done == nil && (len(input.text) > 0 || len(t.images) > 0 || input.draft.visible != ""):
						if confirmEscape("esc again to clear", 500*time.Millisecond) {
							t.playSound("release")
							input.clear()
							t.images = nil
						}
						t.draw(prefix, &input)
					}
					continue
				case 3:
					if pressCtrlC() {
						return nil
					}
					continue
				case 4:
					if len(input.text) == 0 && done == nil {
						return nil
					}
				case '\r':
					ev.submit = true
					line = input.expandedDraft()
				}
				if !ev.submit {
					start, end := input.selectedRange()
					if ev.pasted {
						input.autoSpaceCursor = 0
						if waiting != nil {
							ev.line = strings.NewReplacer("\n", " ", "\t", " ").Replace(ev.line)
							input.insertPaste(ev.line, false)
						} else if err := input.pasteWithImagePaths(t.launchDirectory(), ev.line); err != nil {
							t.print("Could not paste image: " + err.Error() + "\n")
						}
					} else {
						input.edit(ev.key)
					}
					if t.raw && waiting == nil {
						refreshFiles()
						wasVisible := len(input.slash.items) > 0
						input.slash.update(&input)
						if !wasVisible && len(input.slash.items) > 0 {
							t.playSound("toggle")
						}
						input.updateWorkspaceActions()
						if ev.pasted {
							input.pastedSkills(start, end)
						} else {
							input.updateInline()
						}
					}
					t.draw(prefix, &input)
					continue
				}
			}
			keepModelEffort := !directLine && input.slash.keepModelEffort && !input.slash.dismissed
			completeModel := input.slash.command == "/model" && !input.slash.dismissed
			completeEffort := input.slash.command == "/effort" && !input.slash.dismissed
			anchorEffort := input.slash.effortAnchor
			var checkedCopyReplies []string
			if waiting == nil && input.slash.copySnapshot != nil && strings.HasPrefix(strings.TrimSpace(line), "/copy ") {
				var ok bool
				checkedCopyReplies, ok = input.checkCopySnapshot()
				if !ok {
					input.slash.dismissed = false
					t.draw(prefix, &input)
					continue
				}
			}
			if waiting == nil && (done == nil || workingTurn) && strings.Contains(line, ".") && !isSlashCommand(line) {
				if directLine {
					input.setDraft(line)
				}
				if err := input.promoteTypedImagePaths(t.launchDirectory()); err != nil {
					t.print("Could not attach image: " + err.Error() + "\n")
					t.draw(prefix, &input)
					continue
				}
				line = input.expandedDraft()
			}
			if waiting == nil && slashNameEndsAtNewline(line) {
				rememberInput(&input, line)
				t.print("Unknown command. Try /help.\n")
				t.draw(prefix, &input)
				continue
			}
			localCommand := routeSlashCommand(line, input.slash.dismissed)
			if waiting == nil && t.instance != nil {
				fields := strings.Fields(line)
				if len(fields) > 0 && (fields[0] == "/launch" || fields[0] == "/close" || fields[0] == "/agents") {
					input.clear()
					if len(fields) > 1 && (fields[0] != "/launch" || len(fields) > 2) {
						t.print("usage: " + fields[0] + "\n")
					} else {
						if err := t.instance.command(fields[0], strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))); err != nil {
							t.print(err.Error() + "\n")
						}
					}
					t.draw(prefix, &input)
					continue
				}
			}
			if waiting == nil && strings.TrimSpace(line) == "/paste" {
				input.clear()
				startClipboard(true)
				t.draw(prefix, &input)
				continue
			}
			if waiting == nil && (strings.TrimSpace(line) == "/credits" || strings.TrimSpace(line) == "/balance") {
				t.hide()
				input.clear()
				if creditsReply != nil {
					t.print("Credits are still loading.\n")
				} else {
					t.print("Checking credits…\n")
					reply := make(chan string, 1)
					creditsReply = reply
					go func() {
						c, err := gateway.FetchCredits(turns)
						if err != nil {
							reply <- gateway.SafeLine(err.Error())
							return
						}
						reply <- c.Text("")
					}()
				}
				t.draw(prefix, &input)
				continue
			}
			if waiting == nil && client != nil && strings.TrimSpace(line) == "/usage" {
				t.hide()
				if !shortcutCommand {
					input.clear()
				}
				if t.raw {
					statusOffset = 0
					usage.refresh(turns, client, false)
					t.drawUsage(&usage)
				} else {
					t.print(client.Usage(turns, "month", nil).Text())
					t.draw(prefix, &input)
				}
				continue
			}
			if waiting == nil && strings.TrimSpace(line) == "/trace" {
				t.hide()
				if !shortcutCommand {
					input.clear()
				}
				t.saveTrace(turns)
				t.draw(prefix, &input)
				continue
			}
			if command := strings.TrimSpace(line); waiting == nil && (command == "/status" || t.raw && command == "/permissions") {
				t.hide()
				if !shortcutCommand {
					input.clear()
				}
				if command == "/permissions" {
					configured := t.configuredPermissionFields()
					statusTitle = "Permissions"
					panelFields = func() []statusField { return t.permissionFields(configured) }
				} else {
					statusTitle, panelFields = "Status", t.openStatusPanel()
				}
				if t.raw {
					statusOffset = drawStatus(0)
				} else {
					t.print("Status\n" + strings.Join(statusRows(panelFields(), 80), "\n") + "\n")
					t.draw(prefix, &input)
				}
				continue
			}
			spans := input.skillSpans(line)
			fieldsForSwitch := strings.Fields(line)
			if waiting == nil && localCommand && len(fieldsForSwitch) > 0 && fieldsForSwitch[0] == "/workspace" &&
				(done != nil || t.Agent.Session.HasPendingTurn() || t.Agent.Session.HasPendingForegroundWork()) {
				t.hide()
				t.workspaceCommand(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/workspace")), true)
				input.clear()
				t.draw(prefix, &input)
				continue
			}
			if workingTurn && waiting == nil && localCommand && len(fieldsForSwitch) == 1 &&
				(fieldsForSwitch[0] == "/quit" || fieldsForSwitch[0] == "/exit") && t.Agent.Session.HasPendingChildTasks() {
				if !shortcutCommand {
					rememberInput(&input, line)
				}
				closeTurns(agent.ErrUserQuit)
				return nil
			}
			freshSession := workingTurn && len(fieldsForSwitch) == 1 &&
				(fieldsForSwitch[0] == "/new" || fieldsForSwitch[0] == "/clear" || fieldsForSwitch[0] == "/reset")
			switchWhileDelegating := workingTurn && len(fieldsForSwitch) > 0 &&
				(fieldsForSwitch[0] == "/fork" || fieldsForSwitch[0] == "/resume") &&
				!t.Agent.Session.HasPendingTurn() && t.Agent.Session.HasPendingForegroundWork()
			modelCommand := workingTurn && client != nil && len(fieldsForSwitch) > 0 && fieldsForSwitch[0] == "/model"
			effortCommand := workingTurn && len(fieldsForSwitch) == 2 && fieldsForSwitch[0] == "/effort"
			runDuringTurn := modelCommand || effortCommand || shortcutCommand && (line == "/help" || effortShortcut || isSpeedCommand(command))
			if done != nil && waiting == nil && !freshSession && !switchWhileDelegating && !runDuringTurn {
				fields := fieldsForSwitch
				if workingTurn && len(fields) > 0 && (fields[0] == "/image" || fields[0] == "/images" || fields[0] == "/diff") {
					t.hide()
					t.command(strings.TrimSpace(line))
					input.clear()
					t.draw(prefix, &input)
					continue
				}
				if !workingTurn || localCommand {
					t.print("Turn in progress. Press Ctrl-C to interrupt.\n")
					continue
				}
				if strings.TrimSpace(line) == "" && len(t.images) == 0 {
					continue
				}
				catalog, _, releaseSkills := t.Agent.Workspace.DiscoverSkillsPinned()
				skills, report, err := t.Agent.Workspace.ExplicitSkillContext(turns, line, catalog, input.selectedSkills(), t.print)
				releaseSkills()
				var role string
				if err == nil {
					msg := model.Message{Content: line, Images: slices.Concat(t.images, input.draftImages()), SkillContext: skills, SkillLoad: report, SkillSpans: spans}
					if turnCtx != nil && errors.Is(context.Cause(turnCtx), agent.ErrUserInterrupt) {
						role, err = t.Agent.Session.QueueReplacement(msg)
					} else {
						role, err = t.Agent.Session.QueueInput(msg, t.Agent.ChildProvider != nil)
					}
				}
				if err != nil {
					t.print("Could not steer: " + err.Error() + "\n")
					continue
				}
				t.hide()
				marker := "┋ "
				if role == "user" {
					// The foreground loop may already have checked for another prompt.
					// On completion, resume any input it did not claim.
					checkedSession = nil
					marker = "gx> "
				}
				t.printUserMessage(marker, line, spans, input.draftImages()...)
				t.images = nil
				rememberInput(&input, line)
				t.draw(prefix, &input)
				continue
			}
			t.hide()
			if t.raw {
				feedbackExpiry = nil
				t.compactionFeedback = ""
				if input.approval != nil {
					line = input.approval.answer(line)
					if r := input.approval.review; r != nil && (line == "yes" || line == "session") && !r.canConfirm(t) {
						input.set("")
						t.draw(prefix, &input)
						continue
					}
					input.approval.submitFeedback(line)
					closeApprovalScreen()
				}
				if waiting == nil && !localCommand && (strings.TrimSpace(line) != "" || len(t.images)+len(input.draftImages()) > 0) {
					t.printUserMessage(prefix, line, spans, input.draftImages()...)
				} else {
					t.print(prefix + line + "\n")
				}
			}
			if waiting != nil {
				waiting.response <- strings.TrimSpace(line)
				waiting = nil
				input = savedDraft
				prefix = "gx> "
				if len(input.text) > 0 {
					t.draw(prefix, &input)
				}
				continue
			}
			if localCommand {
				line = strings.TrimSpace(line)
			}
			draftImages := input.draftImages()
			selectedSkills := input.selectedSkills()
			if !shortcutCommand {
				rememberInput(&input, line)
			}
			if t.raw && line == "/mcp" && done == nil {
				browser = &mcpMenu{}
				browser.refresh(input.loadServers())
				nextBrowserRefresh = time.Now().Add(serverCompletionInterval)
				statusOffset = 0
				t.drawMCPMenu(browser)
				continue
			}
			if t.raw && line == "/help" {
				overDraft := len(t.images) > 0 || shortcutCommand && (len(input.text) > 0 || input.draft.visible != "")
				helpMenu = openCommandHelp(t.ModCommand != nil, overDraft)
				statusOffset = 0
				t.drawHelp(helpMenu)
				continue
			}
			fields := strings.Fields(line)
			if len(fields) > 0 && (fields[0] == "/settings" || fields[0] == "/statusline") {
				compact := fields[0] == "/statusline"
				switch {
				case len(fields) == 1 && t.raw:
					settingsMenu = &settingsPanel{statusOnly: compact, catalog: catalog, attempted: catalog != nil && time.Since(catalogLoaded) < 5*time.Second}
					statusOffset = 0
					t.drawSettings(settingsMenu, historyEnabled)
					continue
				case len(fields) == 1:
					panel := &settingsPanel{statusOnly: compact, catalog: catalog}
					for _, r := range panel.rows() {
						t.print(r.label + ": " + t.settingValue(panel, r.key, historyEnabled) + "\n")
					}
				case compact && len(fields) == 2 && slices.Contains([]string{"context", "session", "workspace"}, fields[1]):
					if err := t.toggleStatusItem(fields[1], true); err != nil {
						t.print(err.Error() + "\n")
					}
				default:
					t.print("usage: /settings or /statusline [context|session|workspace]\n")
				}
				t.draw(prefix, &input)
				continue
			}
			if len(fields) > 0 && fields[0] == "/undo" {
				if len(fields) != 1 {
					t.print("usage: /undo\n")
					t.draw(prefix, &input)
					continue
				}
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				go func(result chan error) {
					t.print(undoNotice(ctx, t.Agent) + "\n")
					result <- nil
				}(done)
				continue
			}
			if len(fields) > 0 && fields[0] == "/compact" {
				if len(fields) != 1 {
					t.print("usage: /compact\n")
					t.draw(prefix, &input)
					continue
				}
				if client != nil && client.Protocol == "gateway" && model.GatewayCompactionVendor(client.TurnModel()) != "" && t.Agent.Session.HasRawContext() {
					if t.Agent.Session.SwapRequestedCompaction(client.TurnModel()) != client.TurnModel() {
						t.print(manualCompactionNotice(client.TurnModel(), t.raw) + "\n")
					}
					t.print("Context will be compacted before your next message.\n")
					t.draw(prefix, &input)
					continue
				}
				t.Agent.Session.SwapRequestedCompaction("")
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				manualCompaction = true
				compacted = false
				notice := manualCompactionNotice(t.Model, t.raw)
				go func(result chan error) {
					var err error
					compacted, err = t.Agent.Compact(ctx, notice)
					result <- err
				}(done)
				continue
			}
			if len(fields) > 0 && fields[0] == "/logout" && t.NewProvider != nil {
				target := "vercel"
				if client.Connection == nil && (client.Protocol == "codex" || client.Protocol == "google" || client.Protocol == "grok") {
					target = client.Protocol
				}
				wantsDisconnect := false
				named := false
				valid := true
				for _, arg := range fields[1:] {
					if arg == "--disconnect" && !wantsDisconnect {
						wantsDisconnect = true
					} else if !named && slices.Contains([]string{"codex", "vercel", "gateway", "google", "grok"}, arg) {
						target = arg
						named = true
					} else {
						valid = false
						break
					}
				}
				if valid && wantsDisconnect && target != "google" {
					t.print("/logout: --disconnect works only with google\n")
					t.draw(prefix, &input)
					continue
				}
				if !valid {
					t.print("usage: /logout [codex | vercel | grok | google [--disconnect]]\n")
					t.draw(prefix, &input)
					continue
				}
				catalog = nil
				creditsReply = nil
				t.Agent.ClearGrants()
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				go func(ch chan error) {
					if wantsDisconnect {
						notice, warning, err := googleauth.Disconnect(ctx)
						if notice != "" {
							t.print(notice + "\n")
						}
						if warning != "" {
							t.print(warning + "\n")
						}
						ch <- err
						return
					}
					if target == "grok" {
						r, err := gateway.GrokLogout(ctx)
						if r.Deleted {
							t.print("Signed out of Grok.\n")
						} else if err == nil {
							t.print("No Grok login session found.\n")
						}
						if r.Unconfirmed {
							t.print("Grok token revocation could not be confirmed.\n")
						}
						ch <- err
						return
					}
					if target == "google" {
						message, err := googleauth.Logout(ctx)
						if err == nil {
							t.print(message + "\n")
						}
						ch <- err
						return
					}
					if target == "codex" {
						result, err := t.NewProvider("codex").Logout()
						message, warning := result.SubscriptionMessages("Codex")
						if warning != "" {
							t.print(warning + "\n")
						}
						if err == nil || result.Deleted {
							t.print(message + "\n")
						}
						ch <- err
						return
					}
					r, err := gateway.VercelLogout(ctx)
					if err == nil || r.Deleted {
						t.print(r.Message() + "\n")
					}
					if msg := r.Warning(); msg != "" {
						t.print(msg + "\n")
					}
					ch <- err
				}(done)
				continue
			}
			if len(fields) > 0 && (fields[0] == "/provider" || fields[0] == "/login") && t.NewProvider != nil {
				if len(fields) > 1 && fields[1] == "vercel" && input.gatewayMethods && !slices.Contains(offeredProviders, "vercel") {
					fields[1] = "gateway"
				}
				switch {
				case len(fields) == 1:
					picker = t.providerPicker(offeredProviders, client.Protocol, input.providerSources)
					picker.login = fields[0] == "/login"
					prefix = picker.prefix()
					t.drawPicker(picker, prefix)
				case len(fields) == 3 && fields[1] == "gateway" && fields[2] == "api-key" && input.gatewayMethods:
					keys, active, err := gateway.GatewayKeyOptions(turns)
					if err != nil {
						t.print("Could not check the Gateway credentials: " + err.Error() + "\n")
					}
					if client.Protocol != "gateway" || client.Connection != nil {
						active = ""
					}
					input.gatewayActiveKey = active
					switch {
					case len(keys) == 0:
						t.print("Set AI_GATEWAY_API_KEY or enable stored API keys.\n")
						t.draw(prefix, &input)
					case len(keys) == 1 && keys[0] == "new":
						startSwitch("gateway", true, "stored_key")
					default:
						input.gatewayKeys = keys
						input.set(fields[0] + " gateway api-key ")
						input.slash.update(&input)
						t.draw(prefix, &input)
					}
				case len(fields) == 4 && fields[1] == "gateway" && fields[2] == "api-key" && input.gatewayMethods:
					switch fields[3] {
					case "env":
						startSwitch("gateway", false, "ai_gateway_api_key")
					case "saved":
						startSwitch("gateway", false, "stored_key")
					case "new":
						startSwitch("gateway", true, "stored_key")
					default:
						t.print("Choose env, saved or new.\n")
						t.draw(prefix, &input)
					}
				case len(fields) == 3 && fields[1] == "gateway" && fields[2] == "oauth" && input.gatewayMethods:
					startTeams("", true)
				case len(fields) == 2 && fields[0] == "/login" && fields[1] == "gateway" && input.gatewayMethods && (!t.raw || directLine):
					startTeams("", false)
				case len(fields) == 2 && fields[1] == "google" && input.googleMethods && t.raw && !directLine:
					input.set(fields[0] + " google ")
					input.slash.update(&input)
					t.draw(prefix, &input)
				case len(fields) == 2 && slices.Contains(offeredProviders, fields[1]):
					chooseProvider(fields[1], fields[0] == "/login", t.raw && !directLine)
				case len(fields) == 3 && fields[1] == "google" && input.googleMethods:
					switch strings.ToLower(fields[2]) {
					case "api-key":
						startSwitch("google", true, profile.GeminiAPIKey)
					case "plan":
						saved, err := googleauth.HasSession()
						if err != nil {
							t.print(err.Error() + "\n")
							t.draw(prefix, &input)
							break
						}
						startSwitch("google", !saved, profile.GoogleSubscription)
					default:
						t.print("usage: " + fields[0] + " google [plan|api-key]\n")
						t.draw(prefix, &input)
					}
				default:
					t.print("usage: " + fields[0] + " [" + strings.Join(offeredProviders, "|") + "]\n")
					t.draw(prefix, &input)
				}
				continue
			}
			if len(fields) > 0 && (fields[0] == "/fast" || fields[0] == "/ultrafast") {
				if shortcutCatalog != nil && speedWait != nil {
					loadCatalog(line)
					continue
				}
				if lookup := t.speedCommand(line, client, catalog, catalog != nil); lookup != "" {
					if workingTurn {
						lookup = line
					}
					loadCatalog(lookup)
					continue
				}
				t.draw(prefix, &input)
				continue
			}
			catalogEffort := len(fields) > 0 && fields[0] == "/effort" && len(fields) <= 2 && supportsCatalogEffort()
			if catalogEffort && completeEffort && catalog == nil && shortcutCatalog != nil && shortcutSession == t.Agent.Session && shortcutProvider == client && shortcutModelID == t.Model {
				pendingShortcuts = append(pendingShortcuts, catalogShortcut{command: line, completeEffort: true, anchorEffort: anchorEffort})
				continue
			}
			if catalogEffort && catalog != nil {
				applyCatalog(line)
				continue
			}
			if len(fields) > 1 && fields[0] == "/model" && client != nil {
				command := strings.TrimSpace(line)
				if completeModel && catalog == nil && shortcutCatalog != nil && shortcutSession == t.Agent.Session && shortcutProvider == client && shortcutModelID == t.Model {
					pendingShortcuts = append(pendingShortcuts, catalogShortcut{command: command})
				} else if catalog != nil {
					t.typedModel(client, catalog, strings.TrimPrefix(command, "/model"), keepModelEffort)
					prefix = "gx> "
					t.draw(prefix, &input)
				} else {
					loadCatalog(command)
				}
				continue
			}
			if line == "/model" && client != nil && (workingTurn || t.raw && client.Connection != nil) {
				openModelCatalog()
				continue
			}
			if (line == "/model" && client != nil) || catalogEffort {
				loadCatalog(line)
				continue
			}
			if t.raw && line == "/workspace" {
				menu, err := t.openWorkspaceMenu()
				if err != nil {
					t.print(err.Error() + "\n")
					t.draw(prefix, &input)
				} else {
					workspacePicker = menu
					t.drawWorkspaceMenu(menu)
				}
				continue
			}
			if fields := strings.Fields(line); len(fields) > 0 && (fields[0] == "/fork" || line == "/resume") {
				if line == "/resume" {
					picker = t.openResumePicker(false, &resumeCatalog)
				} else if line != "/fork" {
					t.print("usage: /fork\n")
				} else {
					picker = t.openForkPicker()
				}
				if picker != nil {
					prefix = picker.prefix()
					t.drawPicker(picker, prefix)
				} else {
					t.draw(prefix, &input)
				}
				continue
			}
			if len(fields) > 0 && fields[0] == "/skills" && (len(fields) == 1 || fields[1] == "list" || fields[1] == "show") {
				focus := ""
				if len(fields) > 1 && fields[1] == "show" {
					focus = strings.TrimSpace(strings.TrimPrefix(line, "/skills show"))
				}
				picker = t.openSkillsPicker(focus)
				if picker != nil {
					prefix = picker.prefix()
					t.drawPicker(picker, prefix)
				} else {
					t.draw(prefix, &input)
				}
				continue
			}
			if len(fields) > 0 && fields[0] == "/trust" {
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				go func(result chan error, args []string) {
					start, err := t.folderTrust(ctx, args)
					if start && ctx.Err() == nil {
						t.Agent.MCP.StartConfigured(turns, t.Storage, t.Agent.Workspace.LaunchDirectory, httpChanged)
					}
					result <- err
				}(done, fields[1:])
				continue
			}
			if len(fields) >= 2 && fields[0] == "/hook" && fields[1] == "test" && t.HookCommand != nil {
				hookRunning = true
				t.print("Running /hook test…\n")
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				go func(result chan error, line string) {
					var output strings.Builder
					args, err := commandArgs(line)
					if err == nil {
						err = t.HookCommand(ctx, t.Storage, args[1:], &output)
					}
					if ctx.Err() != nil {
						output.Reset()
						output.WriteString("/hook test was cancelled. Its hooks were stopped.\n")
					}
					if output.Len() > 0 {
						t.print(output.String())
						err = nil
					}
					result <- err
				}(done, line)
				continue
			}
			if interactiveTTY && t.ModCommand != nil && len(fields) >= 2 && fields[0] == "/mods" && (fields[1] == "add" || fields[1] == "update") {
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				go func(result chan error, line string) { result <- t.runMods(ctx, line) }(done, line)
				continue
			}
			if len(fields) >= 2 && fields[0] == "/mcp" && (fields[1] == "add" || fields[1] == "show" || fields[1] == "login" || fields[1] == "logout") {
				args, err := commandArgs(line)
				if err != nil {
					t.print(err.Error() + "\n")
					t.draw(prefix, &input)
				} else {
					startMCPCommand(args[1:], nil)
				}
				continue
			}
			if len(fields) >= 2 && fields[0] == "/permissions" && (strings.EqualFold(fields[1], "remember") || strings.EqualFold(fields[1], "revoke")) {
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				go func(result chan error, command string) { result <- t.changeSavedRule(ctx, command) }(done, line)
				continue
			}
			if len(fields) >= 2 && fields[0] == "/skills" && (fields[1] == "add" || fields[1] == "install") {
				ctx, stop := context.WithCancel(turns)
				cancel = stop
				done = make(chan error, 1)
				arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "/skills")), fields[1]))
				go func(result chan error) {
					message, err := t.installSkills(ctx, arg)
					if err == nil {
						t.print(strings.TrimSuffix(message, "\n") + "\n")
					}
					result <- err
				}(done)
				continue
			}
			if len(fields) > 0 && fields[0] == "/sandbox" {
				prompt, notice := sandboxSetup(t.Storage, t.Agent.Workspace.LaunchDirectory, fields[1:])
				if notice != "" {
					t.print(notice + "\n")
					t.draw(prefix, &input)
					continue
				}
				line = prompt
				localCommand = false
				t.printUserMessage(prefix, line, nil)
			}
			if localCommand {
				priorID := t.Agent.Session.ID()
				if checkedCopyReplies != nil && len(fields) > 0 && fields[0] == "/copy" {
					t.copyReply(strings.TrimSpace(strings.TrimPrefix(line, "/copy")), checkedCopyReplies)
					t.draw(prefix, &input)
					continue
				}
				quit, handled := t.command(line)
				if quit {
					return nil
				}
				if handled {
					if priorID != t.Agent.Session.ID() {
						input.killed = killedText{}
						t.images = nil
						input.clear()
					}
					t.draw(prefix, &input)
					continue
				}
			}
			if strings.TrimSpace(line) == "" && len(t.images) == 0 {
				t.draw(prefix, &input)
				continue
			}
			ctx := startTurnContext()
			done = make(chan error, 1)
			images := slices.Concat(t.images, draftImages)
			t.images = nil
			workingTurn = true
			if t.raw {
				t.startTurnClock()
			}
			if t.raw {
				submittedPrompt = model.Message{Content: line, Images: images, SkillSpans: spans}
			}
			go func(result chan error) { result <- t.Agent.RunWithSkills(ctx, line, images, selectedSkills, spans...) }(done)
		}
	}
}

func (t *Terminal) workspaceCommand(args string, busy bool) {
	w := t.Agent.Workspace
	fields := strings.Fields(args)
	action := "list"
	path := ""
	if len(fields) > 0 {
		action = fields[0]
		path = strings.TrimSpace(strings.TrimPrefix(args, action))
	}
	switch action {
	case "list", "clear":
		if path != "" {
			t.print("usage: /workspace [add PATH|remove PATH|clear]\n")
			return
		}
	case "add", "remove":
		if path != "" {
			break
		}
		fallthrough
	default:
		t.print("usage: /workspace [add PATH|remove PATH|clear]\n")
		return
	}
	before := w.DirectoryRows
	if busy {
		if action != "list" {
			t.print("Workspace changes are unavailable until the active and queued work finishes.\n")
			return
		}
	} else if action == "list" {
		var err error
		before, err = w.RefreshDirectories()
		if err != nil {
			t.print("Workspace refresh rejected: " + err.Error() + "\n")
			return
		}
	}
	rows := before
	var out strings.Builder
	if action != "list" {
		const reloadFailure = "Workspace settings are uncertain and could not be reloaded: "
		changed, restore, err := w.ChangeDirectories(t.Storage, action, path)
		var reconciliation profile.DirectoryReconciliation
		uncertain := errors.As(err, &reconciliation)
		if uncertain && reconciliation != profile.DirectoryIntended {
			if reconciliation == profile.DirectoryPrevious {
				t.print("Workspace settings durability is uncertain; reloaded settings match the previous state, so the update is not active.\n")
			} else {
				t.print("Workspace settings durability is uncertain; reloaded settings match neither the requested nor previous state, so runtime access is unchanged.\n")
			}
			return
		}
		if err != nil && !uncertain {
			prefix := "Workspace settings were not changed: "
			var failure *profile.DirectoryChangeError
			if errors.As(err, &failure) {
				switch failure.Phase {
				case profile.DirectoryStage:
					prefix = "Workspace update rejected: "
				case profile.DirectoryReload:
					prefix = reloadFailure
				}
			}
			t.print(prefix + err.Error() + "\n")
			return
		}
		rows = w.DirectoryRows
		if uncertain {
			t.print("Workspace settings durability is uncertain; reloaded settings match the requested update.\n")
			return
		}

		fmt.Fprintf(&out, "[workspace] %s saved_changed=%t runtime_changed=%t launch_flag_can_restore=%t\n", args, changed, !slices.Equal(before, rows), restore)
		if restore {
			out.WriteString("warning: repeating --add-dir can restore removed access on the next launch\n")
		}
	}
	fmt.Fprintf(&out, "[workspace] primary=%s\n[workspace] saved_suppressed=%t limit=%d\n", w.LaunchDirectory, w.DirectoryLaunch.SuppressSaved, profile.DirectoryLimit)
	if len(rows) == 0 {
		out.WriteString("[workspace] additional directories: (none)\n")
	} else {
		out.WriteString("[workspace] additional directories:\n")
		for _, r := range rows {
			fmt.Fprintf(&out, " - %s saved=%t command_line=%t available=%t active=%t\n", r.Path, r.Saved, r.CommandLine, r.Available, r.Active)
		}
	}
	t.print(out.String())
}
