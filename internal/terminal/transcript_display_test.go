package terminal

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gx/internal/debugtrace"
)

func TestViewportUsesOnlyVisibleHistory(t *testing.T) {
	var d transcriptDisplay
	d.append("earlier\n", func(int) string { t.Fatal("rendered offscreen history"); return "" })
	d.append("reply> ", nil)
	d.append("old\n", func(int) string { return "one\ntwo\n" })
	d.append("tool\nnext\n", nil)
	text := viewportText("", d.entries, true, 12, 3)
	if rows := projectViewport(text, false, 12, 4).rows; !slices.Equal(rows, []string{"two", "tool", "next"}) {
		t.Fatal(rows)
	}
	text = viewportText("reply> ", d.entries[2:], false, 12, 3)
	if rows := projectViewport(text, false, 12, 4).rows; !slices.Equal(rows, []string{"reply> old", "tool", "next"}) {
		t.Fatal(rows)
	}
}

func TestOpenReplyLineAtViewportEdge(t *testing.T) {
	const body = "one\ntwo\npartial"
	visible := projectViewport(body, false, 10, 2)
	if !visible.open || !slices.Equal(visible.rows, []string{"two", "partial"}) {
		t.Fatal(visible)
	}
	draft := projectViewport(body, true, 10, 2)
	if draft.open || draft.pending != "partial" || !slices.Equal(draft.rows, []string{"two"}) {
		t.Fatal(draft)
	}
}

func TestResizeReplaysPlainTranscriptAtNewWidth(t *testing.T) {
	var out bytes.Buffer
	term := Terminal{Out: &out, raw: true, frame: "gx> draft"}
	term.display.width, term.display.height = 16, 12
	term.display.append("0123456789abcdef\n", nil)
	for _, tc := range []struct {
		width int
		want  string
	}{
		{8, "01234567\r\n89abcdef\r\n"},
		{16, "0123456789abcdef\r\n"},
	} {
		out.Reset()
		term.resizeTranscriptLocked(tc.width, 12, 1)
		if !strings.HasSuffix(out.String(), tc.want) {
			t.Fatalf("width %d: got %q, want suffix %q", tc.width, out.String(), tc.want)
		}
	}
}

func TestFrameTraceReportsShortWrite(t *testing.T) {
	var log bytes.Buffer
	term := Terminal{Out: partialTerminalOutput{}, frameTrace: debugtrace.Trace{Out: &log}}
	term.paintFrame("private draft", 0, 80, 24)
	if !strings.Contains(log.String(), "accepted_bytes=2 complete=false") || strings.Contains(log.String(), "private draft") {
		t.Fatalf("unexpected frame trace: %q", log.String())
	}
}

func TestSettledResizeRestoresHistoryAndKeepsPendingOutput(t *testing.T) {
	var out bytes.Buffer
	term := Terminal{Out: &out, raw: true, frame: "gx> draft", viewerOpen: true}
	term.display.width, term.display.height = 45, 8
	var history strings.Builder
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&history, "row-%02d\n", i)
	}
	term.display.append(history.String(), nil)
	term.display.append("old width\n", func(width int) string { return fmt.Sprintf("width=%d\n", width) })
	term.display.append("incomplete reply", nil)
	if done, err := term.settleResize(45, 8, ""); done || err != nil || out.Len() != 0 {
		t.Fatalf("resize reached alternate screen: done=%v err=%v", done, err)
	}
	term.viewerOpen = false
	if done, err := term.settleResize(45, 8, ""); !done || err != nil {
		t.Fatalf("resize failed: done=%v err=%v", done, err)
	}
	frame := out.String()
	want := strings.ReplaceAll(history.String(), "\n", "\r\n") + "width=45\r\ngx> draft"
	if !strings.Contains(frame, want) || strings.Count(frame, "row-") != 80 || strings.Contains(frame, "incomplete reply") {
		t.Fatalf("invalid reset frame %q", frame)
	}
	if term.tail.String() != "incomplete reply" || strings.Contains(term.display.painted, "row-00") {
		t.Fatal("resize lost pending reply or retained offscreen projection")
	}
}
