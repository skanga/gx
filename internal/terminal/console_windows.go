package terminal

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"
	"unicode/utf16"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/windows"
)

// Keep Windows console line editing and echo enabled. Ctrl-C can complete a
// pending ReadConsoleW with zero characters. os.File.Read maps this to EOF,
// which would exit gx while the signal handler is cancelling the turn.
func readNativeConsole(in io.Reader, send func(inputEvent) bool) bool {
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(f.Fd()) {
		return false
	}
	var chunk [4096]uint16
	var line []uint16
	for {
		var n uint32
		err := syscall.ReadConsole(syscall.Handle(f.Fd()), &chunk[0], uint32(len(chunk)), &n, nil)
		if errors.Is(err, syscall.ERROR_OPERATION_ABORTED) {
			line = line[:0]
			continue
		}
		if err != nil {
			send(inputEvent{eof: true, err: err})
			return true
		}
		if n == 0 {
			line = line[:0]
			continue
		}
		for _, c := range chunk[:n] {
			switch c {
			case '\r':
			case '\n':
				if !send(inputEvent{submit: true, line: string(utf16.Decode(line))}) {
					return true
				}
				line = line[:0]
			case 26:
				send(inputEvent{eof: true})
				return true
			default:
				line = append(line, c)
			}
		}
	}
}

func terminalPromptReader(*os.File, []byte, int) func(context.Context) (string, error) { return nil }

func ProbePromptBackground(_ context.Context, in *os.File, _ io.Writer) (*bool, func(context.Context) (string, error), error) {
	return nil, NewPromptReader(in), nil
}

func hideInputEcho(file *os.File) (func(), error) {
	fd := windows.Handle(file.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(fd, &mode); err != nil {
		return nil, err
	}
	if err := windows.SetConsoleMode(fd, mode&^windows.ENABLE_ECHO_INPUT); err != nil {
		return nil, err
	}
	return func() { _ = windows.SetConsoleMode(fd, mode) }, nil
}
