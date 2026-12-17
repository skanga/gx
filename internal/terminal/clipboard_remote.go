package terminal

import (
	"bufio"
	"encoding/base64"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"gx/internal/attachment"
)

const (
	pngMIME               = "aW1hZ2UvcG5n"
	clipboardImageRequest = "\x1b[?5522$p\x1b]5522;type=read;" + pngMIME + "\x1b\\"
	clipboardMalformed    = "terminal sent an unreadable clipboard image; paste again"
	clipboardTimeout      = "terminal didn't send the clipboard image; paste again"
	clipboardUnsupported  = "this terminal can't send clipboard images; attach a file with /image <path>"
	pasteMalformed        = "terminal sent an unreadable clipboard paste; paste again"
	maxClipboardPacket    = 8192
)

type clipboardWireEvent struct {
	started   bool
	mode      bool
	supported bool
	packet    string
	failure   string
}

type pasteOffer struct {
	password    string // validated base64, used only in the terminal read request
	primary     bool
	sawList     bool
	hasPassword bool
	mimes       []byte
}

func (o *pasteOffer) readRequest(imageAllowed bool) (mime, request string) {
	types := strings.Fields(string(o.mimes))
	for _, t := range []string{"text/plain;charset=utf-8", "text/plain", "image/png"} {
		if (imageAllowed || t != "image/png") && slices.Contains(types, t) {
			mime = base64.StdEncoding.EncodeToString([]byte(t))
			break
		}
	}
	if mime == "" {
		return "", ""
	}
	request = "\x1b]5522;type=read"
	if o.primary {
		request += ":loc=primary"
	}
	if o.password != "" {
		request += ":pw=" + o.password
	}
	return mime, request + ":name=UGFzdGUgZXZlbnQ=;" + mime + "\x1b\\"
}

type clipboardPacket struct {
	kind, status, mime, password, location, payload string
	hasPassword, hasLocation                        bool
}

func parseClipboardPacket(raw string) (p clipboardPacket) {
	header, payload, _ := strings.Cut(raw, ";")
	p.payload = payload
	for _, field := range strings.Split(header, ":") {
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			return clipboardPacket{}
		}
		switch k {
		case "type":
			p.kind = v
		case "status":
			p.status = v
		case "mime":
			p.mime = v
		case "pw":
			p.password = v
			p.hasPassword = true
		case "loc":
			p.location = v
			p.hasLocation = true
		}
	}
	return p
}

// A paste listing and its eventual payload must belong to the same field.
// An answer or approval amendment takes focus over a login or picker.
type pasteTarget struct {
	answer  *composer
	picker  *sessionPicker
	login   *loginInput
	blocked bool
}

func focusedPasteTarget(q *question, picker *sessionPicker, login *loginInput, blocked bool) pasteTarget {
	if q != nil {
		if b := q.batch; b != nil && !b.choicesOnly && b.selected[b.current] == len(b.entries[b.current].Options) {
			return pasteTarget{answer: &b.drafts[b.current]}
		}
		if q.batch == nil && q.approval != nil {
			if draft := q.approval.feedbackDraft(); draft != nil {
				return pasteTarget{answer: draft}
			}
		}
		return pasteTarget{blocked: true}
	}
	if picker != nil && picker.forkQuestion > 0 {
		return pasteTarget{blocked: true}
	}
	return pasteTarget{picker: picker, login: login, blocked: blocked}
}

type terminalClipboardRead struct {
	target       pasteTarget
	timer        *time.Timer
	timeout      <-chan time.Time
	awaitingMode bool
	discarding   bool
	receiving    bool
	listing      bool
	data         []byte
	offer        *pasteOffer
	eventMIME    string
}

func (r *terminalClipboardRead) reset() {
	if r.timer != nil {
		r.timer.Stop()
	}
	*r = terminalClipboardRead{}
}

func (r *terminalClipboardRead) wait(d time.Duration) {
	if r.timer == nil {
		r.timer = time.NewTimer(d)
	} else {
		r.timer.Reset(d)
	}
	r.timeout = r.timer.C
}

func (r *terminalClipboardRead) start() {
	r.awaitingMode = true
	r.wait(2 * time.Second)
}

// A cancelled or incomplete transfer may have more DATA packets already in
// flight. Drain that transfer before accepting a new image for another draft.
func (r *terminalClipboardRead) abandon() {
	if r.timer == nil {
		return
	}
	r.data = nil
	r.offer = nil
	r.awaitingMode = false
	r.discarding = true
	r.wait(5 * time.Second)
}

func (r *terminalClipboardRead) expire() string {
	if r.discarding {
		r.reset()
		return ""
	}
	if r.awaitingMode {
		r.reset()
		return clipboardUnsupported
	}
	notice := clipboardTimeout
	if r.offer != nil || r.eventMIME != "" {
		notice = "terminal didn't send the clipboard paste; paste again"
	}
	r.abandon()
	return notice
}

func (r *terminalClipboardRead) receiveAt(ev clipboardWireEvent, target pasteTarget) clipboardResult {
	if (r.offer != nil || r.eventMIME != "") && !r.discarding && r.target != target {
		r.abandon()
	}
	result := r.receive(ev)
	if r.offer != nil {
		r.target = target
	}
	return result
}

func (r *terminalClipboardRead) receive(ev clipboardWireEvent) clipboardResult {
	p := parseClipboardPacket(ev.packet)
	if r.timer == nil {
		if ev.failure != "" || p.kind != "read" || p.status != "OK" {
			return clipboardResult{}
		}
		return r.beginOffer(p)
	}
	if ev.started {
		// An in-progress packet has its own one-second inactivity timeout.
		r.timeout = nil
		return clipboardResult{}
	}
	r.timeout = r.timer.C
	if ev.mode {
		if r.awaitingMode {
			if !ev.supported {
				r.reset()
				return clipboardResult{notice: clipboardUnsupported}
			}
			r.awaitingMode = false
			r.wait(time.Minute)
		}
		return clipboardResult{}
	}
	kind, status, mime, payload := p.kind, p.status, p.mime, p.payload
	listingMetadata := p.hasPassword || p.hasLocation
	if r.discarding {
		if kind == "read" && (status == "DONE" || status == "EPERM" || status == "ENOSYS" || status == "EBUSY") {
			r.reset()
		} else if status == "OK" || status == "DATA" {
			r.wait(5 * time.Second)
		}
		return clipboardResult{}
	}
	if ev.failure != "" {
		r.abandon()
		return clipboardResult{notice: ev.failure}
	}
	if kind == "" {
		r.abandon()
		return clipboardResult{notice: clipboardMalformed}
	}
	if kind != "read" {
		return clipboardResult{}
	}
	if r.offer != nil {
		return r.receiveOffer(p)
	}
	// An unsolicited paste listing shares the read packet type. Its MIME
	// list and closing DONE belong to that listing, not the image request.
	if status == "OK" && (listingMetadata || r.receiving) || status == "DATA" && mime == "Lg==" {
		r.listing = true
		return clipboardResult{}
	}
	if r.listing && status == "DONE" {
		r.listing = false
		return clipboardResult{}
	}
	r.awaitingMode = false
	r.wait(5 * time.Second)
	switch status {
	case "OK":
		r.receiving = true
		return clipboardResult{}
	case "DATA":
		if !r.receiving {
			r.abandon()
			return clipboardResult{notice: clipboardMalformed}
		}
		wanted := r.eventMIME
		if wanted == "" {
			wanted = pngMIME
		}
		if mime != wanted {
			return clipboardResult{}
		}
		chunk, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			r.abandon()
			return clipboardResult{notice: clipboardMalformed}
		}
		if wanted != pngMIME && len(r.data)+len(chunk) > pasteLimit {
			r.abandon()
			return clipboardResult{notice: pasteLimitNotice}
		}
		if len(r.data)+len(chunk) > attachment.MaxImageBytes {
			r.abandon()
			return clipboardResult{notice: "clipboard image is too large"}
		}
		r.data = append(r.data, chunk...)
		return clipboardResult{}
	case "DONE":
		data := r.data
		text := r.eventMIME != "" && r.eventMIME != pngMIME
		r.reset()
		if text {
			if len(data) == 0 {
				return clipboardResult{notice: "clipboard is empty"}
			}
			return clipboardText(data)
		}
		if len(data) == 0 {
			return clipboardResult{notice: "no image found on clipboard"}
		}
		img, err := attachment.ImageFromBytes("clipboard.png", data)
		if err != nil || img.MediaType != "image/png" {
			return clipboardResult{notice: clipboardMalformed}
		}
		return clipboardResult{image: &img}
	case "EPERM":
		event := r.eventMIME != ""
		r.reset()
		if event {
			return clipboardResult{disableEvents: true, notice: "The terminal blocked gx from reading the clipboard, so gx turned off paste events. Paste again."}
		}
		return clipboardResult{notice: "clipboard access denied; allow it in the terminal and paste again"}
	case "EBUSY":
		r.reset()
		return clipboardResult{notice: "terminal clipboard is busy; paste again"}
	case "ENOSYS":
		r.reset()
		return clipboardResult{notice: clipboardUnsupported}
	default:
		r.abandon()
		return clipboardResult{notice: clipboardMalformed}
	}
}

func (r *terminalClipboardRead) beginOffer(p clipboardPacket) clipboardResult {
	password, err := base64.StdEncoding.DecodeString(p.password)
	if err != nil || len(password) > 128 || p.hasLocation && p.location != "primary" {
		r.discarding = true
		r.wait(5 * time.Second)
		return clipboardResult{notice: pasteMalformed}
	}
	r.offer = &pasteOffer{password: base64.StdEncoding.EncodeToString(password), primary: p.hasLocation, hasPassword: p.hasPassword}
	clear(password)
	r.wait(5 * time.Second)
	return clipboardResult{}
}

func (r *terminalClipboardRead) receiveOffer(p clipboardPacket) clipboardResult {
	if p.status == "OK" {
		if !r.offer.hasPassword && !r.offer.sawList {
			r.reset()
			return r.beginOffer(p)
		}
		if !p.hasPassword || p.password != r.offer.password {
			r.listing = true
			return clipboardResult{}
		}
	}
	if r.listing {
		if p.status == "DONE" {
			r.listing = false
		}
		return clipboardResult{}
	}
	if p.hasPassword && (!r.offer.hasPassword || p.password != r.offer.password) {
		r.abandon()
		return clipboardResult{notice: pasteMalformed}
	}
	switch p.status {
	case "DATA":
		chunk, err := base64.StdEncoding.DecodeString(p.payload)
		if p.mime != "Lg==" {
			if !r.offer.hasPassword && !r.offer.sawList {
				r.reset()
			}
			return clipboardResult{}
		}
		if err != nil || len(r.offer.mimes)+len(chunk) > 4096 {
			r.abandon()
			return clipboardResult{notice: pasteMalformed}
		}
		r.offer.sawList = true
		r.offer.mimes = append(r.offer.mimes, chunk...)
		r.wait(5 * time.Second)
		return clipboardResult{}
	case "DONE":
		offer := r.offer
		r.reset()
		if !offer.sawList {
			if offer.hasPassword {
				return clipboardResult{notice: pasteMalformed}
			}
			return clipboardResult{}
		}
		return clipboardResult{offer: offer}
	default:
		r.abandon()
		return clipboardResult{notice: pasteMalformed}
	}
}

// Frame OSC separately from keystrokes. A delayed or unsolicited reply must
// never become draft text, even after the request has been cancelled.
func readTerminalOSC(reader *bufio.Reader, source *terminalInputReader, send func(inputEvent) bool) error {
	source.timed = true
	defer func() { source.timed = false }()
	var body strings.Builder
	escaped, oversize := false, false
	for {
		b, err := reader.ReadByte()
		if err == os.ErrDeadlineExceeded {
			if !send(inputEvent{wire: &clipboardWireEvent{failure: clipboardTimeout}}) {
				return io.EOF
			}
			source.timed = false
			return discardClipboardSuffix(reader)
		}
		if err != nil {
			return err
		}
		if b == 7 || escaped && b == '\\' {
			break
		}
		if escaped {
			oversize = true
		}
		escaped = b == 27
		if !escaped {
			if body.Len() < maxClipboardPacket+len("5522;") {
				body.WriteByte(b)
				if body.Len() == len("5522;") && body.String() == "5522;" && !send(inputEvent{wire: &clipboardWireEvent{started: true}}) {
					return io.EOF
				}
			} else {
				oversize = true
			}
		}
	}
	if !oversize {
		if light, ok := backgroundReply(body.String()); ok {
			if !send(inputEvent{background: &light}) {
				return io.EOF
			}
			return nil
		}
	}
	if payload, ok := strings.CutPrefix(body.String(), "5522;"); ok {
		ev := clipboardWireEvent{packet: payload}
		if oversize {
			ev.failure = clipboardMalformed
		}
		if !send(inputEvent{wire: &ev}) {
			return io.EOF
		}
	}
	return nil
}

func discardClipboardSuffix(reader *bufio.Reader) error {
	// Consume a late suffix, stopping at its terminator or an ordinary key.
	for range maxClipboardPacket {
		b, err := reader.ReadByte()
		if err != nil {
			return err
		}
		if b == 7 {
			return nil
		}
		if !(b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || strings.IndexByte("+/=:;_-$", b) >= 0) {
			return reader.UnreadByte()
		}
	}
	return nil
}

// Clipboard read requests can contain an opaque password supplied by the
// terminal. Deliver them to the foreground device outside visual recordings.
func (t *Terminal) writeClipboardControl(request string) error {
	if t.instance == nil || t.instance.host.tape == nil {
		return t.writeControl(request)
	}
	h := t.instance.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active != t.instance || h.menu {
		return nil
	}
	_, err := h.file.WriteString(request)
	return err
}
