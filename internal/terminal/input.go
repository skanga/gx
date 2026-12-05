package terminal

import (
	"bufio"
	"io"
	"time"
)

type inputEvent struct {
	key                 key
	line                string
	submit, eof, pasted bool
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
			esc = "\x1b"
			if !paste && reader.Buffered() == 0 {
				complete := make(chan struct{})
				delivered = complete
				escapeTimer = time.AfterFunc(70*time.Millisecond, func() { defer close(complete); send(inputEvent{key: 27}) })
			}
			continue
		}
		if esc != "" {
			if esc == "\x1b" && r != '[' && r != 'O' {
				esc = ""
				continue
			}
			esc += string(r)
			if len(esc) == 2 || (r < 0x40 && len(esc) < 32) {
				continue
			}
			switch esc {
			case "\x1b[200~":
				paste = true
			case "\x1b[201~":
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
			if r == '\r' || r == '\n' {
				r = ' '
			}
			if r < 32 && r != '\t' {
				continue
			}
		}
		if !send(inputEvent{key: key(r), pasted: paste}) {
			return
		}
	}
}

var escapeKeys = map[string]key{
	"\x1b[A": up, "\x1b[B": down, "\x1b[C": right, "\x1b[D": left,
	"\x1b[H": home, "\x1b[F": end, "\x1bOH": home, "\x1bOF": end,
	"\x1b[1~": home, "\x1b[4~": end, "\x1b[3~": del,
}
