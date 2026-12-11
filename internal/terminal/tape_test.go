package terminal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type partialTerminalOutput struct{}

func (partialTerminalOutput) Write([]byte) (int, error) { return 2, io.ErrShortWrite }

func TestTapeRecordsOnlyAcceptedOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.fxtape")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tape := terminalTape{file: file, out: partialTerminalOutput{}, last: time.Now()}
	defer tape.close()
	n, err := tape.Write([]byte("abcd"))
	if n != 2 || !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("terminal result = %d, %v", n, err)
	}
	frame, err := os.ReadFile(path)
	if err != nil || len(frame) != 11 || frame[4] != 1 || binary.LittleEndian.Uint32(frame[5:]) != 2 || string(frame[9:]) != "ab" {
		t.Fatalf("recorded frame %x, %v", frame, err)
	}
}

func TestTapeFailurePreservesTerminalOutput(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "broken")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	tracePath := filepath.Join(t.TempDir(), "trace.log")
	t.Setenv("GX_TRACE_LOG", tracePath)
	t.Setenv("GX_TRACE_SCOPES", "record")
	var output bytes.Buffer
	tape := terminalTape{file: file, out: &output, last: time.Now()}
	defer tape.close()
	for _, text := range []string{"first", " second"} {
		if n, err := tape.Write([]byte(text)); n != len(text) || err != nil {
			t.Fatalf("terminal result = %d, %v", n, err)
		}
	}
	trace, err := os.ReadFile(tracePath)
	if err != nil || bytes.Count(trace, []byte("capture stopped after a frame write failure")) != 1 || bytes.Contains(trace, []byte("first")) {
		t.Fatalf("trace %q: %v", trace, err)
	}
	if tape.file != nil || output.String() != "first second" {
		t.Fatalf("recording active = %v, output = %q", tape.file != nil, output.String())
	}
}
