//go:build !windows && !js

package terminal

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"
)

// Wait for canonical input or cancellation before reading stdin. A withdrawn
// prompt must release the terminal even if the user never presses Return.
func terminalPromptReader(file *os.File, buffered []byte, limit int) func(context.Context) (string, error) {
	fd := int32(file.Fd())
	if !term.IsTerminal(uintptr(fd)) {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		readEnd, writeEnd, err := os.Pipe()
		if err != nil {
			return "", err
		}
		defer readEnd.Close()
		stop := context.AfterFunc(ctx, func() { writeEnd.Close() })
		defer func() {
			if stop() {
				writeEnd.Close()
			}
		}()
		poll := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}, {Fd: int32(readEnd.Fd()), Events: unix.POLLIN}}
		for {
			if err := ctx.Err(); err != nil {
				buffered = nil
				discardPromptInput(int(fd))
				return "", err
			}
			if i := bytes.IndexByte(buffered, '\n'); i >= 0 {
				line := trimPromptLine(string(buffered[:i+1]))
				buffered = buffered[i+1:]
				if limit > 0 && len(line) > limit {
					return "", fmt.Errorf("input line exceeds %d bytes", limit)
				}
				return line, nil
			}
			if limit > 0 && len(buffered) > limit+1 {
				return "", fmt.Errorf("input line exceeds %d bytes", limit)
			}
			_, err := unix.Poll(poll, -1)
			if err == unix.EINTR || ctx.Err() != nil {
				continue
			}
			if err != nil {
				return "", err
			}
			var chunk [4096]byte
			n, err := file.Read(chunk[:])
			buffered = append(buffered, chunk[:n]...)
			if err != nil || n == 0 {
				line := string(buffered)
				buffered = nil
				if err == nil {
					err = io.EOF
				}
				return line, err
			}
		}
	}
}

func hideInputEcho(file *os.File) (func(), error) {
	fd := int(file.Fd())
	state, err := unix.IoctlGetTermios(fd, getPromptMode)
	if err != nil {
		return nil, err
	}
	hidden := *state
	hidden.Lflag &^= unix.ECHO | unix.ECHONL
	if err := unix.IoctlSetTermios(fd, setPromptMode, &hidden); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, setPromptMode, state) }, nil
}
