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

type screenPoint struct{ row, column int }

type inputEvent struct {
	readAt                 time.Time
	click, cursorReport    *screenPoint
	pageRows               int
	agentID                string
	background             *terminalBackground
	deviceAttributes       bool
	schemeLight            *bool
	chord                  string
	wire                   *clipboardWireEvent
	key                    key
	line                   string
	submit, eof, pasted    bool
	pasteSuffixDropped     bool
	pasteStart, emptyPaste bool
	ignoredKey             bool
	notice                 string
	err                    error
}

func readInput(in io.Reader, raw bool, events chan<- inputEvent, stop <-chan struct{}) {
	readTerminalInput(in, raw, events, stop, nil)
}

const escapeWait = 30 * time.Millisecond

func controlLetter(r rune) bool {
	return r >= 1 && r <= 26 && r != 8 && r != 9 && r != 10 && r != 13
}

func readTerminalInput(in io.Reader, raw bool, events chan<- inputEvent, stop <-chan struct{}, tape *terminalTape) {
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
	source := &terminalInputReader{Reader: in, tape: tape}
	reader := bufio.NewReader(source)
	sendKey := func(ev inputEvent) bool {
		ev.readAt = source.readAt
		return send(ev)
	}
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
		previousRead := source.readAt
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
		// An unfinished CSI or SS3 report expires silently. Compare read
		// timestamps so bytes already buffered together never time out.
		if len(esc) >= 2 && esc != "\x1b\x1b" && !modePrefix {
			timeout := escapeWait
			if strings.HasPrefix(esc, "\x1b[<") {
				timeout = 250 * time.Millisecond
			}
			if source.readAt.Sub(previousRead) >= timeout {
				esc = ""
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
				escapeTimer = time.AfterFunc(escapeWait, func() { defer close(complete); send(inputEvent{key: 27}) })
			}
			continue
		}
		// A control chord immediately after Escape belongs to the next
		// input handler, even when both arrived in one read.
		if esc == "\x1b" && controlLetter(r) {
			if !sendKey(inputEvent{key: 27}) {
				return
			}
			esc = ""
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
				// X10 encodes the button and two coordinates as raw bytes.
				source.timed = true
				var report [3]byte
				_, err := io.ReadFull(reader, report[:])
				source.timed = false
				if err == nil && report[0] >= 32 {
					if k := wheelKey(int(report[0]) - 32); k != 0 && !send(inputEvent{key: k}) {
						return
					}
				}
			case "\x1b[200~":
				if !send(inputEvent{pasteStart: true}) {
					return
				}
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
				} else if report, ok := strings.CutPrefix(esc, "\x1b[<"); ok {
					if ev, ok := sgrMouse(report); ok && !send(ev) {
						return
					}
				} else if point := cursorPositionReport(esc); point != nil {
					if !send(inputEvent{cursorReport: point}) {
						return
					}
				} else if k, ok := escapeKeys[esc]; ok {
					chord, _ := shortcutReport(esc)
					if !sendKey(inputEvent{key: k, chord: chord}) {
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
					if (ok || chord != "") && !sendKey(ev) {
						return
					}
				}
			}
			esc = ""
			continue
		}
		ev := inputEvent{key: key(r)}
		if controlLetter(r) {
			ev.chord = "ctrl+" + string('a'+r-1)
		}
		if !sendKey(ev) {
			return
		}
	}
}

// Apply an inactivity timeout while reading a framed paste or terminal reply.
type terminalInputReader struct {
	tape *terminalTape
	io.Reader
	timed  bool
	readAt time.Time
}

func (r *terminalInputReader) Read(data []byte) (int, error) {
	if file, ok := r.Reader.(*os.File); ok && r.timed {
		if err := waitTerminalInput(file); err != nil {
			return 0, err
		}
	}
	n, err := r.Reader.Read(data)
	r.readAt = time.Now()
	if n > 0 && r.tape != nil && r.tape.input {
		r.tape.recordInput(data[:n])
	}
	return n, err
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

// Ctrl+D closes an empty search and deletes forward in a populated one.
// Menus holding a draft for a shortcut handle Ctrl+D separately.
func (ev inputEvent) queryKey(empty bool) key {
	if ev.key != 4 {
		return ev.key
	}
	if empty {
		return 27
	}
	return del
}

func wheelKey(button int) key {
	if button&64 != 0 {
		switch button & 3 {
		case 0:
			return wheelUp
		case 1:
			return wheelDown
		}
	}
	return 0
}

func sgrMouse(report string) (inputEvent, bool) {
	fields, press := strings.CutSuffix(report, "M")
	if !press || len(report) > 18 {
		return inputEvent{}, false
	}
	parts := strings.Split(fields, ";")
	if len(parts) != 3 {
		return inputEvent{}, false
	}
	var values [3]int
	for i, field := range parts {
		for _, digit := range field {
			if digit < '0' || digit > '9' {
				return inputEvent{}, false
			}
			values[i] = min(65535, values[i]*10+int(digit-'0'))
		}
	}
	button, column, row := values[0], values[1], values[2]
	if column == 0 || row == 0 {
		return inputEvent{}, false
	}
	if k := wheelKey(button); k != 0 {
		return inputEvent{key: k}, true
	}
	if button&127 == 0 {
		return inputEvent{click: &screenPoint{row, column}}, true
	}
	return inputEvent{}, false
}

func cursorPositionReport(sequence string) *screenPoint {
	if !strings.HasSuffix(sequence, "R") || !strings.HasPrefix(sequence, "\x1b[") {
		return nil
	}
	r, c, ok := strings.Cut(sequence[2:len(sequence)-1], ";")
	if !ok {
		return nil
	}
	row, e1 := strconv.ParseUint(r, 10, 16)
	column, e2 := strconv.ParseUint(c, 10, 16)
	if e1 != nil || e2 != nil || row == 0 || column == 0 {
		return nil
	}
	return &screenPoint{int(row), int(column)}
}

// A keyboard report with no binding still ends a pending double press.
func escapeKeyReport(sequence string) (inputEvent, bool) {
	meta := strings.HasPrefix(sequence, "\x1b\x1b")
	if meta {
		// A second Escape marks a Meta-prefixed key. It modifies movement
		// without assigning a configurable chord to the combined report.
		seq := sequence[1:]
		if len(seq) == 2 {
			k, ok := escapeKeys[seq]
			return inputEvent{key: k}, ok
		}
		if len(seq) >= 3 && (seq[1] == '[' || seq[1] == 'O') {
			final := seq[len(seq)-1]
			if name := navigationShortcut[final]; strings.ContainsRune("ABCDHF", rune(final)) {
				params := seq[2 : len(seq)-1]
				bits := 2
				if params != "" {
					code, mod, ok := strings.Cut(params, ";")
					n, err := strconv.ParseUint(mod, 10, 16)
					if !ok || code != "1" || err != nil || n == 0 {
						return inputEvent{}, false
					}
					bits |= int(n - 1)
				}
				return inputEvent{key: navigationKey(name, bits)}, true
			}
			if len(seq) == 3 && seq[1] == 'O' {
				k, ok := escapeKeys[seq]
				return inputEvent{key: k}, ok
			}
		}
		sequence = seq
	}
	if len(sequence) == 2 && sequence[1] >= 32 && sequence[1] < 127 {
		return inputEvent{ignoredKey: true}, true
	}
	if len(sequence) < 3 || !strings.HasPrefix(sequence, "\x1b[") {
		return inputEvent{}, false
	}
	code, fields, _ := strings.Cut(sequence[2:len(sequence)-1], ";")
	switch sequence[len(sequence)-1] {
	case '~':
		if code != "27" {
			return inputEvent{}, false
		}
		fields, code, _ = strings.Cut(fields, ";")
	case 'Z':
		if code == "1" {
			if mod, err := strconv.ParseUint(fields, 10, 16); err == nil && mod > 1 {
				return inputEvent{key: backTab}, true
			}
		}
		return inputEvent{}, false
	case 'u':
	default:
		return inputEvent{}, false
	}
	mods, event, qualified := strings.Cut(fields, ":")
	if qualified && event != "1" && event != "2" {
		return inputEvent{}, false
	}
	if code == "27" {
		switch mods {
		case "", "1", "65", "129", "193":
			return inputEvent{key: 27}, true
		}
	}
	n, err := strconv.ParseUint(code, 10, 32)
	if err != nil {
		return inputEvent{}, false
	}
	// Kitty assigns private codes to keypad characters. Caps Lock and
	// Num Lock do not change what they type.
	modifier := uint64(1)
	if fields != "" {
		modifier, err = strconv.ParseUint(mods, 10, 16)
		if err != nil || modifier == 0 || modifier > 256 {
			return inputEvent{ignoredKey: true}, true
		}
	}
	bits := (modifier - 1) & 63
	if meta {
		switch n {
		case 'd', 'D':
			return inputEvent{key: deleteWordRight}, true
		case 'o', 'O', ' ':
			return inputEvent{ignoredKey: true}, true
		}
	}
	if fallback := reportedTextKey(n, bits); fallback != 0 {
		return inputEvent{key: fallback}, true
	}
	if bits <= 15 {
		if name := kittyNavigation[n]; name != "" {
			if meta && (name == "up" || name == "down" || name == "left" || name == "right") {
				bits |= 2
			}
			return inputEvent{key: navigationKey(name, int(bits))}, true
		}
		switch n {
		case 57426:
			switch {
			case bits&8 != 0:
				return inputEvent{key: 11}, true
			case bits&6 != 0:
				return inputEvent{key: deleteWordRight}, true
			case bits == 0:
				return inputEvent{key: del}, true
			}
		}
	}
	if n == 9 {
		if bits&1 != 0 {
			return inputEvent{key: backTab}, true
		}
		return inputEvent{key: 9}, true
	}
	if n == 127 {
		switch {
		case bits&8 != 0:
			return inputEvent{key: 21}, true
		case bits&6 != 0:
			return inputEvent{key: deleteWordLeft}, true
		default:
			return inputEvent{key: 127}, true
		}
	}
	if n == 13 || n == 57414 && bits <= 15 {
		if bits&3 != 0 {
			return inputEvent{key: insertNewline}, true
		}
		return inputEvent{key: 13}, true
	}
	if !meta && bits <= 1 {
		switch {
		case n >= 57399 && n <= 57408:
			return inputEvent{key: key('0' + n - 57399)}, true
		case n >= 57409 && n <= 57413:
			return inputEvent{key: key("./*-+"[n-57409])}, true
		case n == 57415:
			return inputEvent{key: '='}, true
		}
	}
	return inputEvent{ignoredKey: true}, true
}

// Kitty and modifyOtherKeys encode modified letters explicitly. Decode the
// built-in action independently from the optional personal shortcut chord.
func reportedTextKey(code, mods uint64) key {
	if code == ' ' && mods == 1 {
		return ' '
	}
	if code == '_' && mods&4 != 0 {
		return 31
	}
	letter := code
	if letter >= 'A' && letter <= 'Z' {
		letter += 'a' - 'A'
	}
	if letter < 'a' || letter > 'z' {
		return 0
	}
	if mods&8 != 0 {
		switch letter {
		case 'a':
			return selectAll
		case 'z':
			if mods&1 != 0 {
				return redoEdit
			}
			return 31
		case 'c':
			return copySelection
		case 'x':
			return cutSelection
		case 'r':
			return openAllSessions
		}
	}
	if mods&5 == 5 {
		switch letter {
		case 'a':
			return selectHome
		case 'b':
			return selectLeft
		case 'e':
			return selectEnd
		case 'f':
			return selectRight
		}
	}
	if mods&2 != 0 {
		switch code {
		case 'b', 'f':
			move := wordLeft
			if code == 'f' {
				move = wordRight
			}
			if mods&1 != 0 {
				return kittySelection[move]
			}
			return move
		case 'd', 'D':
			return deleteWordRight
		}
	}
	if mods&4 != 0 && (letter != 'o' || mods == 4) {
		return key(letter - 'a' + 1)
	}
	return 0
}

var kittyNavigation = map[uint64]string{
	57352: "up", 57353: "down", 57417: "left", 57418: "right",
	57419: "up", 57420: "down", 57421: "page_up", 57422: "page_down", 57423: "home", 57424: "end",
}

// The four columns give plain, Alt, Ctrl and Super movement. Shift extends
// the resulting movement into a selection.
var navigationMoves = map[string][4]key{
	"page_up":   {pageUp, pageUp, pageUp, pageUp},
	"page_down": {pageDown, pageDown, pageDown, pageDown},
	"left":      {left, wordLeft, wordLeft, home},
	"right":     {right, wordRight, wordRight, end},
	"up":        {up, paragraphUp, up, draftStart},
	"down":      {down, paragraphDown, down, draftEnd},
	"home":      {home, home, draftStart, draftStart},
	"end":       {end, end, draftEnd, draftEnd},
}

func navigationKey(name string, bits int) key {
	column := 0
	switch {
	case bits&8 != 0:
		column = 3
	case bits&2 != 0:
		// Alt has no H/F movement in fx. It falls back to the plain key.
		if name == "home" || name == "end" {
			return navigationMoves[name][0]
		}
		column = 1
	case bits&4 != 0:
		column = 2
	}
	move := navigationMoves[name][column]
	if bits&1 != 0 {
		return kittySelection[move]
	}
	return move
}

var kittySelection = map[key]key{
	pageUp: selectPageUp, pageDown: selectPageDown,
	left: selectLeft, right: selectRight, up: selectUp, down: selectDown,
	home: selectHome, end: selectEnd, wordLeft: selectWordLeft, wordRight: selectWordRight,
	draftStart: selectDraftStart, draftEnd: selectDraftEnd,
	paragraphUp: selectParagraphUp, paragraphDown: selectParagraphDown,
}

var escapeKeys = map[string]key{
	"\x1b\r": insertNewline, "\x1b\n": insertNewline,
	"\x1b[27;2;13~": insertNewline, "\x1b[27;3;13~": insertNewline, "\x1b[27;5;13~": 13,
	// SS3 reports from terminals in application-keypad mode.
	"\x1bOp": '0', "\x1bOq": '1', "\x1bOr": '2', "\x1bOs": '3', "\x1bOt": '4',
	"\x1bOu": '5', "\x1bOv": '6', "\x1bOw": '7', "\x1bOx": '8', "\x1bOy": '9',
	"\x1bOj": '*', "\x1bOk": '+', "\x1bOl": ',', "\x1bOm": '-', "\x1bOn": '.', "\x1bOo": '/',
	"\x1bOX": '=', "\x1bOM": '\r', "\x1bOA": up, "\x1bOB": down, "\x1bOC": right, "\x1bOD": left,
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
	"\x1bd":    deleteWordRight,
	"\x1b\x7f": deleteWordLeft, "\x1b\b": deleteWordLeft,
	"\x1b[3;3~": deleteWordRight, "\x1b[3;5~": deleteWordRight,
	"\x1b[127;3u": deleteWordLeft, "\x1b[127;5u": deleteWordLeft,
	"\x1b[100;3u": deleteWordRight, "\x1b[27;3;100~": deleteWordRight,
	"\x1b[27;3;127~": deleteWordLeft, "\x1b[27;5;127~": deleteWordLeft,
	"\x1b[57426;3u": deleteWordRight, "\x1b[57426;5u": deleteWordRight,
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
