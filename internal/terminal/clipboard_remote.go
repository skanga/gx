package terminal

import (
	"bufio"
	"encoding/base64"
	"io"
	"os"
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
	maxClipboardPacket    = 8192
)

type clipboardWireEvent struct {
	started   bool
	mode      bool
	supported bool
	packet    string
	failure   string
}

type remoteImageRead struct {
	timer        *time.Timer
	timeout      <-chan time.Time
	awaitingMode bool
	discarding   bool
	receiving    bool
	listing      bool
	data         []byte
}

func (r *remoteImageRead) reset() {
	if r.timer != nil {
		r.timer.Stop()
	}
	*r = remoteImageRead{}
}

func (r *remoteImageRead) wait(d time.Duration) {
	if r.timer == nil {
		r.timer = time.NewTimer(d)
	} else {
		r.timer.Reset(d)
	}
	r.timeout = r.timer.C
}

func (r *remoteImageRead) start() {
	r.awaitingMode = true
	r.wait(2 * time.Second)
}

// A cancelled or incomplete transfer may have more DATA packets already in
// flight. Drain that transfer before accepting a new image for another draft.
func (r *remoteImageRead) abandon() {
	if r.timer == nil {
		return
	}
	r.data = nil
	r.awaitingMode = false
	r.discarding = true
	r.wait(5 * time.Second)
}

func (r *remoteImageRead) expire() string {
	if r.discarding {
		r.reset()
		return ""
	}
	if r.awaitingMode {
		r.reset()
		return clipboardUnsupported
	}
	r.abandon()
	return clipboardTimeout
}

func (r *remoteImageRead) receive(ev clipboardWireEvent) clipboardResult {
	if r.timer == nil {
		return clipboardResult{}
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
	header, payload, _ := strings.Cut(ev.packet, ";")
	var kind, status, mime string
	listingMetadata := false
	for _, field := range strings.Split(header, ":") {
		k, v, valid := strings.Cut(field, "=")
		if !valid {
			kind = ""
			break
		}
		switch k {
		case "type":
			kind = v
		case "status":
			status = v
		case "mime":
			mime = v
		case "pw", "loc":
			listingMetadata = true
		}
	}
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
		if mime != pngMIME {
			return clipboardResult{}
		}
		chunk, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			r.abandon()
			return clipboardResult{notice: clipboardMalformed}
		}
		if len(r.data)+len(chunk) > attachment.MaxImageBytes {
			r.abandon()
			return clipboardResult{notice: "clipboard image is too large"}
		}
		r.data = append(r.data, chunk...)
		return clipboardResult{}
	case "DONE":
		data := r.data
		r.reset()
		if len(data) == 0 {
			return clipboardResult{notice: "no image found on clipboard"}
		}
		img, err := attachment.ImageFromBytes("clipboard.png", data)
		if err != nil || img.MediaType != "image/png" {
			return clipboardResult{notice: clipboardMalformed}
		}
		return clipboardResult{image: &img}
	case "EPERM":
		r.reset()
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

// Frame OSC separately from keystrokes. A delayed or unsolicited reply must
// never become draft text, even after the request has been cancelled.
func readClipboardOSC(reader *bufio.Reader, source *terminalInputReader, send func(inputEvent) bool) error {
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
