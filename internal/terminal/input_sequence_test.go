package terminal

import (
	"io"
	"strings"
	"testing"
	"time"
)

func TestEscapeReplaysControlChords(t *testing.T) {
	for _, r := range "\x01\x03\x06\x07\x0c\x0f\x10\x14\x16\x18\x1a" {
		queue := make(chan inputEvent, 5)
		readInput(strings.NewReader("\x1b"+string(r)), true, queue, nil)
		close(queue)
		first, second := <-queue, <-queue
		if first.key != 27 || second.key != key(r) || second.chord != "ctrl+"+string('a'+r-1) || !(<-queue).eof {
			t.Fatalf("%d: %+v %+v", r, first, second)
		}
	}
}

func TestPartialSequenceExpiresWithoutEscape(t *testing.T) {
	in, out := io.Pipe()
	defer in.Close()
	queue := make(chan inputEvent, 8)
	go readInput(in, true, queue, nil)
	io.WriteString(out, "\x1b[1;")
	time.Sleep(3 * escapeWait)
	io.WriteString(out, "Dx")
	out.Close()
	for _, want := range []key{'D', 'x'} {
		if ev := <-queue; ev.key != want {
			t.Fatalf("got %+v want %d", ev, want)
		}
	}
	if ev := <-queue; !ev.eof {
		t.Fatal(ev)
	}
}

func TestMetaAndModifiedNavigation(t *testing.T) {
	for wire, want := range map[string]key{
		"\x1b\x1b[57417;2u": selectWordLeft, "\x1b\x1b[57352u": paragraphUp,
		"\x1b\x1b[100u": deleteWordRight,
		"\x1b\x1bOD":    wordLeft, "\x1b\x1bOC": wordRight,
		"\x1b\x1b[1;2D": selectWordLeft, "\x1b\x1b[1;2B": selectParagraphDown,
		"\x1b\x1b\x7f": deleteWordLeft, "\x1b\x1b\r": insertNewline,
		"\x1b[1;2Z": backTab, "\x1b[1;6Z": backTab,
	} {
		queue := make(chan inputEvent, 8)
		readInput(strings.NewReader(wire), true, queue, nil)
		close(queue)
		if ev := <-queue; ev.key != want || ev.chord != "" || !(<-queue).eof {
			t.Errorf("%q: %+v want %d", wire, ev, want)
		}
	}
}
