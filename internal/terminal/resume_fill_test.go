package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

type resumeTape struct {
	data       bytes.Buffer
	largest    int
	brokenUTF8 bool
}

func (t *resumeTape) Write(p []byte) (int, error) {
	t.brokenUTF8 = t.brokenUTF8 || !utf8.Valid(p)
	t.largest = max(t.largest, len(p))
	return t.data.Write(p)
}

func TestResumeLargeAssistantTranscript(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	s := session.NewEphemeral(t.TempDir())
	var history strings.Builder
	for i := 0; i < 40000; i++ {
		fmt.Fprintf(&history, "history %05d %s\n", i, strings.Repeat("ab", 60))
	}
	history.WriteString(strings.Repeat("界", 75000) + "\n")
	reply := strings.TrimSuffix(history.String(), "\n")
	if err := s.Append(model.Message{Role: "assistant", Content: reply}); err != nil {
		t.Fatal(err)
	}
	var tape resumeTape
	term := Terminal{Out: &tape, raw: true, Host: &HostTerminal{Size: func() (int, int) { return 100, 40 }}, Agent: &agent.Agent{Session: s}}
	term.transcript()
	want := "assistant> " + strings.ReplaceAll(history.String(), "\n", "\r\n")
	if tape.data.String() != want {
		t.Fatalf("resumed transcript differs from saved rows (got %d bytes, want %d)", tape.data.Len(), len(want))
	}
	if tape.brokenUTF8 {
		t.Fatal("a terminal write split a UTF-8 character")
	}
	if tape.largest > 160*1024 {
		t.Fatalf("largest terminal write was %d bytes, want at most 160 KiB", tape.largest)
	}
}

func TestResizeLongResumedScrollback(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	s := session.NewEphemeral(t.TempDir())
	var history strings.Builder
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&history, "history line %05d %s\n", i, strings.Repeat("ab", 80))
	}
	if err := s.Append(model.Message{Role: "assistant", Content: strings.TrimSuffix(history.String(), "\n")}); err != nil {
		t.Fatal(err)
	}
	var tape resumeTape
	out := resumeOutput{out: &tape}
	term := Terminal{Out: &out, resumeWrites: &out, raw: true, Host: &HostTerminal{Size: func() (int, int) { return 100, 40 }}, Agent: &agent.Agent{Session: s}}
	term.transcript()
	for _, width := range []int{72, 120, 100} {
		term.resizeTranscriptLocked(width, 32, 1)
	}
	if out.live.Len() != 0 {
		t.Fatalf("resize queued %d bytes of history for a second paint", out.live.Len())
	}
	// A settled reset replaces the unfinished fill. Live control messages
	// survive and pending history appears exactly once in the reset frame.
	if out.tick() == nil {
		t.Fatal("expected an active history fill")
	}
	const control = "\x1b]0;session title\x1b\\"
	fmt.Fprint(&out, control)
	done, err := term.settleResize(100, 32, "")
	if err != nil || !done || out.tick() != nil {
		t.Fatalf("settled resize left the fill active: done=%v err=%v", done, err)
	}
	prior, restored, found := strings.Cut(tape.data.String(), "\x1b[3J")
	if !found || !strings.Contains(prior, control) || strings.Contains(prior, "history line") ||
		strings.Count(restored, "history line") != 3000 || strings.Contains(restored, control) {
		t.Fatal("settled resize lost live output or replayed stale history")
	}
	before := tape.data.Len()
	for _, size := range [][2]int{{50, 22}, {130, 40}, {68, 25}, {100, 32}} {
		term.resizeTranscriptLocked(size[0], size[1], 1)
	}
	if extra := tape.data.Len() - before; extra != 0 {
		t.Fatalf("resize rewrote %d bytes after replay", extra)
	}
	// Quotes have explicit continuation markers that must be laid out
	// again even when the underlying terminal rewraps ordinary prose.
	term.replayAssistant("> one two three four five six")
	term.resizeTranscriptLocked(12, 32, 1)
	if !strings.Contains(tape.data.String()[before:], "│ three four\r\n│ five six") {
		t.Fatalf("width-dependent Markdown after resume: %q", tape.data.String()[max(before, tape.data.Len()-350):])
	}
}

func TestResumeOutputPausesInViewer(t *testing.T) {
	t.Setenv("GX_SYNC_UPDATES", "1")
	var tape resumeTape
	out := resumeOutput{out: &tape}
	history := strings.Repeat("saved transcript row\r\n", 6000)
	out.begin()
	fmt.Fprint(&out, history)
	out.end()
	defer out.finish()
	if out.tick() == nil {
		t.Fatal("history was flushed on the caller")
	}
	out.submitted("gx> continue")
	fmt.Fprint(&out, "gx> continue\r\nassistant> next\r\n")
	out.advance(resumeFooter{width: 20, height: 24, showActivity: true})
	if !strings.HasPrefix(tape.data.String(), "\x1b[?2026h") || !strings.HasSuffix(tape.data.String(), "gx> continue\x1b[?2026l") || strings.Contains(tape.data.String(), "assistant>") {
		t.Fatal("live prompt missing from first history slice")
	}
	out.alternateScreen(true)
	fmt.Fprint(&out, enterTranscriptScreen, "transcript viewer")
	before := tape.data.String()
	out.advance(resumeFooter{width: 20, height: 24, showActivity: true})
	if out.tick() != nil || before != tape.data.String() || !strings.HasSuffix(before, "transcript viewer") {
		t.Fatal("viewer output was delayed or overwritten")
	}
	fmt.Fprint(&out, leaveTranscriptScreen)
	out.alternateScreen(false)
	for out.tick() != nil {
		out.advance(resumeFooter{width: 20, height: 24, showActivity: true})
	}
	main := strings.NewReplacer("\x1b[?2026h", "", "\x1b[?2026l", "").Replace(tape.data.String())
	main = strings.ReplaceAll(main, "gx> continue\r\x1b[K", "")
	main = strings.Replace(main, enterTranscriptScreen+"transcript viewer"+leaveTranscriptScreen, "", 1)
	if main != history+"gx> continue\r\nassistant> next\r\n" {
		t.Fatal("saved and live output did not reach scrollback in order")
	}
}

func TestResumeOutputFlushPreservesCharacterBoundaries(t *testing.T) {
	var tape resumeTape
	out := resumeOutput{out: &tape}
	history := strings.Repeat("界", resumeSliceBytes)
	out.begin()
	fmt.Fprint(&out, history)
	out.end()
	fmt.Fprint(&out, history)
	if err := out.finish(); err != nil {
		t.Fatal(err)
	}
	if tape.brokenUTF8 || tape.largest > resumeSliceBytes || tape.data.String() != history+history {
		t.Fatal("early flush split or lost text")
	}
}

func TestResumeToolProgressReplacesOldPaints(t *testing.T) {
	var tape resumeTape
	out := resumeOutput{out: &tape}
	term := Terminal{Out: &out, resumeWrites: &out, Host: &HostTerminal{Size: func() (int, int) { return 80, 24 }}}
	history := strings.Repeat("saved row\r\n", 16000)
	out.begin()
	fmt.Fprint(&out, history)
	out.end()
	defer out.finish()
	out.submitted("gx> run tests")
	for i := 0; i < 10000; i++ {
		term.progress.phase = fmt.Sprintf("Reading record %d", i)
		term.paintTurnProgress()
	}
	if out.live.Len() != 0 || tape.data.Len() != 0 {
		t.Fatal("temporary progress updates forced scrollback to drain")
	}
	out.advance(resumeFooter{width: 80, height: 24, showActivity: true})
	if !strings.Contains(tape.data.String(), "gx> run tests\r\n• Reading record 9999") {
		t.Fatal("latest tool progress missing from replay frame")
	}
	// A blocked device write holds this lock until the terminal drains.
	// The agent installs its shell observer before contacting the provider.
	out.mu.Lock()
	ready := make(chan workspace.ShellOutputObserver, 1)
	go func() { ready <- out.newShellOutput() }()
	var shell workspace.ShellOutputObserver
	select {
	case shell = <-ready:
		out.mu.Unlock()
	case <-time.After(2 * time.Second):
		out.mu.Unlock()
		t.Fatal("turn startup blocked on replay output")
	}
	shell.WriteOutput("one", false, []byte("first line\ncheck "))
	shell.WriteOutput("one", true, []byte("stderr"))
	shell.WriteOutput("one", false, []byte{0xe7})
	shell.WriteOutput("one", false, []byte{0x95, 0x8c, '\n'})
	start := tape.data.Len()
	out.advance(resumeFooter{width: 80, height: 24, showActivity: true})
	if !strings.Contains(tape.data.String()[start:], "gx> run tests\r\n● check 界") {
		t.Fatal("fragmented shell output or stream identity lost")
	}
	shell.FinishOutput("one")
	term.clearProgressLocked()
	start = tape.data.Len()
	for out.tick() != nil {
		out.advance(resumeFooter{width: 80, height: 24, showActivity: true})
	}
	if strings.Contains(tape.data.String()[start:], "check 界") || strings.Contains(tape.data.String()[start:], "Reading record") {
		t.Fatal("finished tool left a stale progress row")
	}
	shell.WriteOutput("detached", true, []byte("later"))
	if out.newShellOutput() != nil || strings.Count(tape.data.String(), "saved row\r\n") != 16000 {
		t.Fatal("shell progress outlived replay or displaced history")
	}
}

func TestResumeFinalFrame(t *testing.T) {
	t.Setenv("GX_SYNC_UPDATES", "1")
	var tape resumeTape
	out := resumeOutput{out: &tape}
	history := strings.Repeat("past\r\n", 8000)
	out.begin()
	fmt.Fprint(&out, history)
	out.end()
	defer out.finish()
	footer := resumeFooter{width: 80, height: 24}
	out.submitted("gx> first")
	out.advance(footer)
	out.interrupt()
	out.submitted("gx> second")
	const live = "gx> first\r\nInterrupted.\r\ngx> second\r\n"
	// A composer redraw queued before the prompt must not expose an empty frame.
	fmt.Fprint(&out, "\x1b[?2026h\r\x1b[K\x1b[?2026l", live)
	before := tape.data.Len()
	out.advance(footer)
	final := tape.data.String()[before:]
	if out.tick() != nil || !strings.HasPrefix(final, "\x1b[?2026h") || !strings.HasSuffix(final, live+"\x1b[?2026l") || strings.Count(final, "\x1b[?2026l") != 1 {
		t.Fatal("last history rows and both live prompts must arrive in one synchronized frame")
	}
	main := strings.NewReplacer("\x1b[?2026h", "", "\x1b[?2026l", "").Replace(tape.data.String())
	main = strings.NewReplacer("gx> first\r\x1b[K", "", "\r\x1b[K", "").Replace(main)
	if main != history+live {
		t.Fatal("history or prompt order changed")
	}
}

func TestResumeLiveOverflow(t *testing.T) {
	var tape resumeTape
	out := resumeOutput{out: &tape}
	history := strings.Repeat("past\r\n", 8000)
	out.begin()
	fmt.Fprint(&out, history)
	out.end()
	defer out.finish()
	live := strings.Repeat("界", 100000)
	n, err := out.Write([]byte(live))
	if err != nil || n != len(live) || tape.brokenUTF8 || tape.data.String() != history+live || tape.largest > 160*1024 {
		t.Fatalf("overflow write returned %d, %v, largest write %d", n, err, tape.largest)
	}
}
