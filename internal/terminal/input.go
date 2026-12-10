package terminal

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type inputEvent struct {
	agentID             string
	background          *terminalBackground
	deviceAttributes    bool
	schemeLight         *bool
	chord               string
	wire                *clipboardWireEvent
	key                 key
	line                string
	submit, eof, pasted bool
	pasteSuffixDropped  bool
	emptyPaste          bool
	ignoredKey          bool
	notice              string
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
	source := &terminalInputReader{Reader: in}
	reader := bufio.NewReader(source)
	esc := ""
	var escapeTimer *time.Timer
	var delivered chan struct{}
	// Deliver a lone Escape after the sequence timeout. An arrow
	// key cancels the timer before any Escape event is delivered.
	defer func() {
		if escapeTimer != nil {
			escapeTimer.Stop()
		}
	}()
	for {
		modePrefix := strings.HasPrefix(esc, "\x1b[?55") && (strings.HasPrefix("\x1b[?5522;", esc) || strings.HasPrefix(esc, "\x1b[?5522;"))
		source.timed = modePrefix
		r, _, err := reader.ReadRune()
		source.timed = false
		if modePrefix && err == os.ErrDeadlineExceeded {
			if !send(inputEvent{wire: &clipboardWireEvent{failure: clipboardTimeout}}) {
				return
			}
			esc = ""
			err = discardClipboardSuffix(reader)
			if err == nil {
				continue
			}
		}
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
			if esc == "\x1b" {
				esc += "\x1b"
			} else {
				esc = "\x1b"
			}
			if reader.Buffered() == 0 {
				complete := make(chan struct{})
				delivered = complete
				escapeTimer = time.AfterFunc(70*time.Millisecond, func() { defer close(complete); send(inputEvent{key: 27}) })
			}
			continue
		}
		if esc != "" {
			introducer := esc == "\x1b" || esc == "\x1b\x1b"
			esc += string(r)
			if esc == "\x1b]" {
				if err := readTerminalOSC(reader, source, send); err != nil {
					if err == io.EOF {
						err = nil
					}
					send(inputEvent{eof: true, err: err})
					return
				}
				esc = ""
				continue
			}
			if introducer && (r == '[' || r == 'O') || !introducer && r < 0x40 && len(esc) < 32 {
				continue
			}
			switch esc {
			case "\x1b[?997;1n", "\x1b[?997;2n":
				light := esc == "\x1b[?997;2n"
				if !send(inputEvent{schemeLight: &light}) {
					return
				}
			case "\x1b[M":
				// X10 sends three mouse bytes after its CSI final.
				source.timed = true
				_, _ = reader.Discard(3)
				source.timed = false
			case "\x1b[200~":
				source.timed = true
				event, err := readPaste(reader)
				source.timed = false
				if err != nil {
					if err == io.EOF {
						err = nil
					}
					send(inputEvent{eof: true, err: err})
					return
				}
				if !send(event) {
					return
				}
			default:
				if strings.HasPrefix(esc, "\x1b[?") && strings.HasSuffix(esc, "c") {
					if !send(inputEvent{deviceAttributes: true}) {
						return
					}
				} else if rest, ok := strings.CutPrefix(esc, "\x1b[?5522;"); ok && len(rest) == 3 && rest[1:] == "$y" {
					if !send(inputEvent{wire: &clipboardWireEvent{mode: true, supported: rest[0] >= '1' && rest[0] <= '3'}}) {
						return
					}
				} else if strings.HasPrefix(esc, "\x1b[<64;") || strings.HasPrefix(esc, "\x1b[<65;") {
					if strings.HasSuffix(esc, "M") {
						k := wheelUp
						if strings.HasPrefix(esc, "\x1b[<65;") {
							k = wheelDown
						}
						if !send(inputEvent{key: k}) {
							return
						}
					}
				} else if k, ok := escapeKeys[esc]; ok {
					chord, _ := shortcutReport(esc)
					if !send(inputEvent{key: k, chord: chord}) {
						return
					}
				} else {
					ev, ok := escapeKeyReport(esc)
					chord, fallback := shortcutReport(esc)
					ev.chord = chord
					if fallback != 0 {
						ev.key = fallback
						ev.ignoredKey = false
					} else if !ok && chord != "" {
						ev.ignoredKey = true
					}
					if (ok || chord != "") && !send(ev) {
						return
					}
				}
			}
			esc = ""
			continue
		}
		ev := inputEvent{key: key(r)}
		if r >= 1 && r <= 26 && r != 8 && r != 9 && r != 10 && r != 13 {
			ev.chord = "ctrl+" + string('a'+r-1)
		}
		if !send(ev) {
			return
		}
	}
}

// Apply an inactivity timeout while reading a framed paste or terminal reply.
type terminalInputReader struct {
	io.Reader
	timed bool
}

func (r *terminalInputReader) Read(data []byte) (int, error) {
	if file, ok := r.Reader.(*os.File); ok && r.timed {
		if err := waitTerminalInput(file); err != nil {
			return 0, err
		}
	}
	return r.Reader.Read(data)
}

const pasteLimit = 8 << 20
const unsupportedPasteNotice = "Pasted text contains unsupported bytes and was not added to the draft."
const pasteLimitNotice = "That edit exceeds the local prompt safety limit and was not applied."

func readPaste(reader *bufio.Reader) (inputEvent, error) {
	const end = "\x1b[201~"
	var text strings.Builder
	matched, accepted := 0, 0
	carried := false
	keep := func(b byte) {
		carried = true
		if b == '\n' || b == '\r' || b == '\t' || b >= 32 && b != 127 {
			if accepted < pasteLimit {
				text.WriteByte(b)
			}
			accepted++
		}
	}
	for {
		b, err := reader.ReadByte()
		if err == os.ErrDeadlineExceeded {
			return inputEvent{notice: "The paste stopped before it finished, so gx dropped it. Paste again."}, nil
		}
		if err != nil {
			return inputEvent{}, err
		}
		if b == end[matched] {
			matched++
			if matched == len(end) {
				break
			}
			continue
		}
		for i := 0; i < matched; i++ {
			keep(end[i])
		}
		matched = 0
		if b == end[0] {
			matched = 1
		} else {
			keep(b)
		}
	}
	// The rest of this delivery could still belong to the clipboard.
	suffix := reader.Buffered()
	_, _ = reader.Discard(suffix)
	event := inputEvent{pasted: true, pasteSuffixDropped: suffix > 0, emptyPaste: !carried && suffix == 0}
	switch {
	case accepted > pasteLimit:
		event.notice = pasteLimitNotice
	case !utf8.ValidString(text.String()):
		event.notice = unsupportedPasteNotice
	default:
		payload := text.String()
		// C1 controls can survive UTF-8 validation. Keep them out of the terminal frame.
		if strings.IndexByte(payload, 0xc2) >= 0 {
			payload = strings.Map(func(r rune) rune {
				if r >= 0x80 && r <= 0x9f {
					return -1
				}
				return r
			}, payload)
		}
		if carried && payload == "" {
			event.notice = unsupportedPasteNotice
		} else {
			event.line = strings.ReplaceAll(strings.ReplaceAll(payload, "\r\n", "\n"), "\r", "\n")
		}
	}
	return event, nil
}

// Ctrl-J and Ctrl-K move the highlight while a composer picker owns input.
func (ev inputEvent) pickerKey() key {
	switch {
	case ev.key == 10 && (ev.chord == "" || ev.chord == "ctrl+j"):
		return down
	case ev.key == 11 && (ev.chord == "" || ev.chord == "ctrl+k"):
		return up
	default:
		return ev.key
	}
}

// A keyboard report with no binding still ends a pending double press.
func escapeKeyReport(sequence string) (inputEvent, bool) {
	if len(sequence) == 2 && sequence[1] >= 32 && sequence[1] < 127 {
		return inputEvent{ignoredKey: true}, true
	}
	if !strings.HasPrefix(sequence, "\x1b[") || !strings.HasSuffix(sequence, "u") {
		return inputEvent{}, false
	}
	code, fields, _ := strings.Cut(sequence[2:len(sequence)-1], ";")
	mods, event, _ := strings.Cut(fields, ":")
	if event != "" && event != "1" && event != "2" {
		return inputEvent{}, false
	}
	if code == "27" {
		switch mods {
		case "", "1", "65", "129", "193":
			return inputEvent{key: 27}, true
		}
	}
	_, err := strconv.ParseUint(code, 10, 32)
	return inputEvent{ignoredKey: true}, err == nil
}

var escapeKeys = map[string]key{
	"\x1b\x1b[A": paragraphUp, "\x1b\x1b[B": paragraphDown,
	"\x1b\x1bOA": paragraphUp, "\x1b\x1bOB": paragraphDown,
	"\x1b[1;2D": selectLeft, "\x1b[1;2C": selectRight, "\x1b[1;2A": selectUp, "\x1b[1;2B": selectDown,
	"\x1b[57417;2u": selectLeft, "\x1b[57418;2u": selectRight, "\x1b[57419;2u": selectUp, "\x1b[57420;2u": selectDown,
	"\x1b[1;4D": selectWordLeft, "\x1b[1;4C": selectWordRight, "\x1b[1;6D": selectWordLeft, "\x1b[1;6C": selectWordRight,
	"\x1b[1;2H": selectHome, "\x1b[1;2F": selectEnd, "\x1b[1;10D": selectHome, "\x1b[1;10C": selectEnd,
	"\x1b[1;9D": home, "\x1b[1;9C": end, "\x1b[97;9u": selectAll, "\x1b[27;9;97~": selectAll,
	"\x1b[Z":      backTab,
	"\x1b[111;5u": 15, "\x1b[27;5;111~": 15,
	"\x1b[5~": pageUp, "\x1b[6~": pageDown,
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
