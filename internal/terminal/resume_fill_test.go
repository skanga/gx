package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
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

func TestResumeOutputPausesInViewer(t *testing.T) {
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
	out.advance("", 20)
	if !strings.HasPrefix(tape.data.String(), "\x1b[?2026h") || !strings.HasSuffix(tape.data.String(), "gx> continue\x1b[?2026l") || strings.Contains(tape.data.String(), "assistant>") {
		t.Fatal("live prompt missing from first history slice")
	}
	out.alternateScreen(true)
	fmt.Fprint(&out, enterTranscriptScreen, "transcript viewer")
	before := tape.data.String()
	out.advance("", 20)
	if out.tick() != nil || before != tape.data.String() || !strings.HasSuffix(before, "transcript viewer") {
		t.Fatal("viewer output was delayed or overwritten")
	}
	fmt.Fprint(&out, leaveTranscriptScreen)
	out.alternateScreen(false)
	for out.tick() != nil {
		out.advance("", 20)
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
