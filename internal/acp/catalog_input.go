package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
)

// Only the catalog watcher touches the reader until the dispatch loop resumes.
// Peeking leaves cancellations and unrelated frames in their original order.
type catalogInput struct {
	reader *bufio.Reader
	file   *os.File
}

func cancelsCatalog(line []byte, request packet) bool {
	if !bytes.Contains(line, []byte("cancel")) {
		return false
	}
	p, issue := parsePacket(line)
	if issue != nil || p.ID != nil || p.Method != "$/cancel_request" {
		return false
	}
	var fields map[string]json.RawMessage
	return json.Unmarshal(p.Params, &fields) == nil && sameRequestID(request.ID, fields["requestId"])
}

func (in *catalogInput) watch(ctx context.Context, request packet, load func(context.Context)) bool {
	if in == nil || in.file == nil {
		load(ctx)
		return false
	}
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	wake, stop, err := os.Pipe()
	if err != nil {
		load(ctx)
		return false
	}
	defer wake.Close()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if in.cancelled(request, wake) {
			cancel()
		}
	}()
	load(wait)
	stop.Close()
	<-stopped
	return wait.Err() != nil
}

func (in *catalogInput) cancelled(request packet, wake *os.File) bool {
	const limit = 8 << 20
	scanned := 0
	for {
		data, _ := in.reader.Peek(in.reader.Buffered())
		for {
			end := bytes.IndexByte(data[scanned:], '\n')
			if end < 0 {
				break
			}
			if cancelsCatalog(data[scanned:scanned+end], request) {
				return true
			}
			scanned += end + 1
		}
		if len(data) >= limit || !inputReady(in.file, wake) {
			return false
		}
		if len(data) == in.reader.Size() {
			in.reader = bufio.NewReaderSize(in.reader, min(limit, len(data)*2))
		}
		if _, err := in.reader.Peek(len(data) + 1); err != nil {
			return true
		}
	}
}
