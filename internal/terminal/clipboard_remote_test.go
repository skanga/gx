package terminal

import (
	"bufio"
	"strings"
	"testing"
)

func TestRemoteImageTransferRecovery(t *testing.T) {
	var r terminalClipboardRead
	defer r.reset()
	packet := func(body string) clipboardResult {
		return r.receive(clipboardWireEvent{packet: "type=read:status=" + body})
	}
	r.start()
	if got := r.expire(); got != clipboardUnsupported || r.timer != nil {
		t.Fatal(got)
	}
	r.start()
	r.receive(clipboardWireEvent{mode: true, supported: true})
	r.receive(clipboardWireEvent{started: true})
	if r.timeout != nil {
		t.Fatal("request expired inside packet")
	}
	packet("OK")
	if r.timeout == nil {
		t.Fatal("missing transfer deadline")
	}
	packet("OK:loc=clipboard")
	packet("DATA:mime=Lg==;aW1hZ2UvcG5n")
	packet("DONE")
	if !r.receiving || r.timeout == nil {
		t.Fatal("paste listing closed the image request")
	}
	packet("DATA:mime=" + pngMIME + ";bad!")
	if !r.discarding {
		t.Fatal("accepted invalid base64")
	}
	if got := packet("DATA:mime=" + pngMIME + ";QUJD"); got.image != nil || len(r.data) != 0 {
		t.Fatal("kept data from failed transfer")
	}
	packet("DONE")
	if r.timer != nil {
		t.Fatal("completed transfer still busy")
	}
	r.start()
	if got := packet("DATA:mime=" + pngMIME + ";QUJD"); got.notice != clipboardMalformed {
		t.Fatal(got)
	}
	packet("DONE")
	r.start()
	if got := packet("DONE"); got.notice != "no image found on clipboard" {
		t.Fatal(got)
	}
}

func TestOversizedOSCPacketDoesNotConsumeFollowingKey(t *testing.T) {
	source := &terminalInputReader{Reader: strings.NewReader("5522;" + strings.Repeat("A", maxClipboardPacket+1) + "\aX")}
	reader := bufio.NewReader(source)
	var result clipboardWireEvent
	err := readClipboardOSC(reader, source, func(ev inputEvent) bool { result = *ev.wire; return true })
	if err != nil || result.failure != clipboardMalformed {
		t.Fatal(result.failure, err)
	}
	if b, err := reader.ReadByte(); b != 'X' || err != nil {
		t.Fatal(b, err)
	}
}
