package terminal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"gx/internal/debugtrace"
	"gx/internal/gateway"

	"github.com/charmbracelet/x/term"
)

// A tape belongs to the physical terminal, including when the user switches sessions.
type terminalTape struct {
	mu         sync.Mutex
	out        io.Writer
	file       *os.File
	storage    string
	notice     string
	silent     bool
	last       time.Time
	cols, rows int
	input      bool
}

func tapeFlag(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "true", "on", "1":
		return true
	case "yes":
		return name != "GX_RECORD_INPUT"
	}
	return false
}

func openTerminalTape(out *os.File, storage, version string) (*terminalTape, error) {
	path := strings.TrimSpace(os.Getenv("GX_RECORD"))
	debug := tapeFlag("GX_DEBUG_RECORD")
	if path == "" && !debug {
		return nil, nil
	}
	var file *os.File
	var err error
	if path == "" {
		dir := filepath.Join(storage, "recordings")
		if storage == "" {
			dir = filepath.Join(os.TempDir(), "gx-recordings")
		}
		if err = os.MkdirAll(dir, 0700); err == nil {
			file, err = os.CreateTemp(dir, fmt.Sprintf("gx-record-%d-*.fxtape", time.Now().UnixMilli()))
		}
	} else if err = os.MkdirAll(filepath.Dir(path), 0700); err == nil {
		file, err = openExplicitTape(path)
	}
	if err == nil {
		cols, rows, _ := term.GetSize(out.Fd())
		if cols <= 0 || rows <= 0 {
			cols, rows = 80, 24
		}
		now := time.Now()
		version = version[:min(len(version), 255)]
		header := []byte("FXTP\x01")
		header = binary.LittleEndian.AppendUint16(header, uint16(cols))
		header = binary.LittleEndian.AppendUint16(header, uint16(rows))
		header = binary.LittleEndian.AppendUint64(header, uint64(now.UnixMilli()))
		header = append(header, byte(len(version)))
		header = append(header, version...)
		if _, err = file.Write(header); err == nil {
			return &terminalTape{
				out: out, file: file, storage: storage, last: now, cols: cols, rows: rows,
				notice: "visual terminal capture: " + gateway.SafeLine(file.Name()) + "\nvisible terminal content, including typed prompt text, is recorded",
				silent: tapeFlag("GX_DEBUG_RECORD_SILENT_BANNER"), input: tapeFlag("GX_RECORD_INPUT"),
			}, nil
		}
		file.Close()
	}
	if !debug {
		return nil, nil
	}
	code, message := recordingStartFailure(err)
	trace := debugtrace.Open(storage, nil)
	defer trace.Close()
	trace.Line("record", "startup recording failed err=%s", code)
	return nil, errors.New("unable to start terminal recording" + message)
}

var errUnsafeTape = errors.New("GX_RECORD must name a regular file")

func recordingStartFailure(err error) (string, string) {
	switch {
	case errors.Is(err, syscall.EFBIG):
		return "FileTooBig", ": a file-size limit was reached."
	case errors.Is(err, syscall.ENOSPC):
		return "NoSpaceLeft", ": the disk is full. Free some space, or unset GX_DEBUG_RECORD."
	case errors.Is(err, os.ErrPermission):
		return "AccessDenied", ": permission denied."
	case errors.Is(err, syscall.EROFS):
		return "ReadOnlyFileSystem", ": the disk is read-only."
	case errors.Is(err, errUnsafeTape):
		return "DurablePathUnsafe", ": GX_RECORD must name a regular file, not a FIFO, device, or folder. Unset GX_RECORD, or name a regular file."
	default:
		return "RecordingStartFailed", "."
	}
}

func openExplicitTape(path string) (*os.File, error) {
	// Open without truncating until the descriptor itself is known to be regular.
	if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
		return nil, errUnsafeTape
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|tapeNonblock, 0600)
	if err != nil {
		switch {
		case errors.Is(err, syscall.ENXIO), errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR):
			return nil, errUnsafeTape
		}
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = errUnsafeTape
	}
	if err == nil {
		err = f.Truncate(0)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (t *terminalTape) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		t.file.Close()
		t.file = nil
	}
}

func (t *terminalTape) frameLocked(kind byte, data []byte) {
	if t.file == nil {
		return
	}
	now := time.Now()
	var header [9]byte
	binary.LittleEndian.PutUint32(header[:4], uint32(min(now.Sub(t.last).Milliseconds(), math.MaxInt32)))
	t.last = now
	header[4] = kind
	binary.LittleEndian.PutUint32(header[5:], uint32(len(data)))
	_, err := t.file.Write(header[:])
	if err == nil {
		_, err = t.file.Write(data)
	}
	if err != nil {
		t.file.Close()
		t.file = nil
		trace := debugtrace.Open(t.storage, nil)
		defer trace.Close()
		trace.Line("record", "capture stopped after a frame write failure")
	}
}

func (t *terminalTape) Write(data []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n, err := t.out.Write(data)
	if n > 0 {
		t.frameLocked(1, data[:n])
	}
	return n, err
}

func (t *terminalTape) recordInput(data []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.frameLocked(2, data)
}

func (t *terminalTape) recordSize(file *os.File) {
	t.mu.Lock()
	defer t.mu.Unlock()
	cols, rows, err := term.GetSize(file.Fd())
	if err != nil || cols <= 0 || rows <= 0 || cols == t.cols && rows == t.rows {
		return
	}
	t.cols, t.rows = cols, rows
	var size [4]byte
	binary.LittleEndian.PutUint16(size[:2], uint16(cols))
	binary.LittleEndian.PutUint16(size[2:], uint16(rows))
	t.frameLocked(3, size[:])
}
