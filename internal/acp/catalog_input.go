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
	reader  *bufio.Reader
	file    *os.File
	request packet
}

func cancelsCatalog(line []byte, request packet) bool {
	if !bytes.Contains(line, []byte("cancel")) {
		return false
	}
	p, issue := parsePacket(line)
	if issue != nil || p.ID != nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(p.Params, &fields) != nil {
		return false
	}
	switch p.Method {
	case "$/cancel_request":
		return sameRequestID(request.ID, fields["requestId"])
	case "session/cancel":
		if request.Method != "session/load" && request.Method != "session/resume" {
			return false
		}
		var opened map[string]json.RawMessage
		if json.Unmarshal(request.Params, &opened) != nil {
			return false
		}
		named := fields["sessionId"]
		return len(named) > 0 && named[0] == '"' && sameRequestID(opened["sessionId"], named)
	}
	return false
}

func (in *catalogInput) watch(ctx context.Context, load func(context.Context)) bool {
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
		if in.cancelled(in.request, wake) {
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

type launchInputKey struct{}

// CheckLaunchCatalog watches only the blocking catalog lookup. Authentication
// and background credit checks retain the lifetime of the editor connection.
func CheckLaunchCatalog(ctx context.Context, check func(context.Context) error) error {
	input, _ := ctx.Value(launchInputKey{}).(*catalogInput)
	var err error
	if input.watch(ctx, func(wait context.Context) { err = check(wait) }) {
		return context.Canceled
	}
	return err
}
