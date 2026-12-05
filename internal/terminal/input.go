package terminal

import (
	"bufio"
	"io"
	"strings"
	"time"
	"unicode"
)

type inputEvent struct {
	key                 key
	line                string
	submit, eof, pasted bool
	pasteSuffixDropped  bool
	err                 error
}

func readInput(in io.Reader, raw bool, events chan<- inputEvent, stop <-chan struct{}) {
	send := func(event inputEvent) bool {
		select {
		case events <- event:
			return true
		case <-stop:
			return false
		}
	}
	if !raw {
		if readNativeConsole(in, send) {
			return
		}
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 4096), 4<<20)
		for scanner.Scan() {
			if !send(inputEvent{line: scanner.Text(), submit: true}) {
				return
			}
		}
		send(inputEvent{eof: true, err: scanner.Err()})
		return
	}
	reader := bufio.NewReader(in)
	esc := ""
	paste := false
	var pasted strings.Builder
	var escapeTimer *time.Timer
	var delivered chan struct{}
	// A lone Escape cancels a picker. An escape sequence from an arrow
	// key cancels the timer before any Escape event is delivered.
	defer func() {
		if escapeTimer != nil {
			escapeTimer.Stop()
		}
	}()
	for {
		r, _, err := reader.ReadRune()
		if escapeTimer != nil {
			if !escapeTimer.Stop() {
				<-delivered
				esc = ""
			} else if err == io.EOF {
				send(inputEvent{key: 27})
			}
			escapeTimer = nil
		}
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			send(inputEvent{eof: true, err: err})
			return
		}
		if r == 27 {
			if esc == "\x1b" && !paste {
				esc += "\x1b"
			} else {
				esc = "\x1b"
			}
			if !paste && reader.Buffered() == 0 {
				complete := make(chan struct{})
				delivered = complete
				escapeTimer = time.AfterFunc(70*time.Millisecond, func() { defer close(complete); send(inputEvent{key: 27}) })
			}
			continue
		}
		if esc != "" {
			introducer := esc == "\x1b" || esc == "\x1b\x1b"
			esc += string(r)
			if introducer && (r == '[' || r == 'O') || !introducer && r < 0x40 && len(esc) < 32 {
				continue
			}
			switch esc {
			case "\x1b[200~":
				paste = true
			case "\x1b[201~":
				if paste {
					// Input following the terminator in this read may be part of
					// the clipboard contents. Only a subsequent read can submit.
					suffix := reader.Buffered()
					_, _ = reader.Discard(suffix)
					text := strings.ReplaceAll(pasted.String(), "\r\n", "\n")
					text = strings.ReplaceAll(text, "\r", "\n")
					if (text != "" || suffix > 0) && !send(inputEvent{pasted: true, line: text, pasteSuffixDropped: suffix > 0}) {
						return
					}
				}
				pasted.Reset()
				paste = false
			default:
				if k, ok := escapeKeys[esc]; ok && !paste && !send(inputEvent{key: k}) {
					return
				}
			}
			esc = ""
			continue
		}
		if paste {
			switch r {
			case '\r', '\n', '\t':
				pasted.WriteRune(r)
			default:
				if !unicode.IsControl(r) {
					pasted.WriteRune(r)
				}
			}
			continue
		}
		if !send(inputEvent{key: key(r)}) {
			return
		}
	}
}

var escapeKeys = map[string]key{
	"\x1b[122;9u": 31, "\x1b[27;9;122~": 31,
	"\x1b[122;10u": redoEdit, "\x1b[27;10;122~": redoEdit,
	"\x1b[95;5u": 31, "\x1b[27;5;95~": 31,
	"\x1bd": deleteWordRight, "\x1b\x1bd": deleteWordRight,
	"\x1b\x7f": deleteWordLeft, "\x1b\b": deleteWordLeft,
	"\x1b[3;3~": deleteWordRight, "\x1b[3;5~": deleteWordRight,
	"\x1b[127;3u": deleteWordLeft, "\x1b[127;5u": deleteWordLeft,
	"\x1b[100;3u": deleteWordRight, "\x1b[27;3;100~": deleteWordRight,
	"\x1b[27;3;127~": deleteWordLeft, "\x1b[27;5;127~": deleteWordLeft,
	"\x1b[57426;3u": deleteWordRight, "\x1b[57426;5u": deleteWordRight,
	"\x1b\x1b[D": wordLeft, "\x1b\x1b[C": wordRight,
	"\x1b\x1bb": wordLeft, "\x1b\x1bf": wordRight,
	"\x1bb": wordLeft, "\x1bf": wordRight,
	"\x1b[1;3D": wordLeft, "\x1b[1;3C": wordRight,
	"\x1b[1;5D": wordLeft, "\x1b[1;5C": wordRight,
	"\x1b[98;3u": wordLeft, "\x1b[102;3u": wordRight,
	"\x1b[27;3;98~": wordLeft, "\x1b[27;3;102~": wordRight,
	"\x1b[57417;3u": wordLeft, "\x1b[57418;3u": wordRight,
	"\x1b[57417;5u": wordLeft, "\x1b[57418;5u": wordRight,
	"\x1b[A": up, "\x1b[B": down, "\x1b[C": right, "\x1b[D": left,
	"\x1b[H": home, "\x1b[F": end, "\x1bOH": home, "\x1bOF": end,
	"\x1b[1~": home, "\x1b[4~": end, "\x1b[3~": del,
}
