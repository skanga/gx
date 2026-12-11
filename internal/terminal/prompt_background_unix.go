//go:build !windows && !js

package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"time"

	"golang.org/x/sys/unix"
)

// Match only the two responses solicited at startup. Keep all other input in
// order for the shared approval and MCP prompt reader.
var themeReplies = regexp.MustCompile(`\x1b\]11;rgb:[[:xdigit:]]{1,4}/[[:xdigit:]]{1,4}/[[:xdigit:]]{1,4}(?:\x07|\x1b\\)|\x1b\[\?[0-9;]*c`)

func splitThemeReplies(data []byte) (light *bool, fenced bool, pending []byte) {
	pending = themeReplies.ReplaceAllFunc(data, func(reply []byte) []byte {
		if reply[1] == '[' {
			fenced = true
		} else {
			body := bytes.TrimSuffix(bytes.TrimSuffix(reply[2:], []byte("\x07")), []byte("\x1b\\"))
			if value, ok := backgroundReply(string(body)); ok {
				light = &value.light
			}
		}
		return nil
	})
	return
}

// ProbePromptBackground borrows the terminal only until the device-attributes
// fence or deadline. ISIG stays enabled so Ctrl-C still reaches askContext.
func ProbePromptBackground(ctx context.Context, in *os.File, out io.Writer) (light *bool, read func(context.Context) (string, error), err error) {
	read = NewPromptReader(in)
	fd := int(in.Fd())
	old, err := unix.IoctlGetTermios(fd, getPromptMode)
	if err != nil {
		return nil, read, nil
	}
	mode := *old
	mode.Lflag &^= unix.ICANON | unix.ECHO | unix.ECHONL
	mode.Cc[unix.VMIN] = 1
	mode.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, setPromptMode, &mode); err != nil {
		return nil, read, nil
	}
	defer func() { err = errors.Join(err, unix.IoctlSetTermios(fd, setPromptMode, old)) }()
	if _, err = io.WriteString(out, backgroundQuery); err != nil {
		return nil, read, err
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	var data []byte
	var chunk [256]byte
	var pending []byte
	var fenced bool
	for len(data) < 4096 && ctx.Err() == nil && !fenced {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		n, err := unix.Poll(poll, int((left+time.Millisecond-1)/time.Millisecond))
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			break
		}
		n, err = in.Read(chunk[:])
		if n > 0 {
			data = append(data, chunk[:n]...)
			light, fenced, pending = splitThemeReplies(data)
		}
		if err != nil || n == 0 {
			break
		}
	}
	next := terminalPromptReader(in, pending, 0)
	if fenced {
		return light, next, nil
	}
	// If the reply was late or split by the deadline, the terminal driver
	// delivers the remaining bytes with the next canonical input line.
	read = func(ctx context.Context) (string, error) {
		line, err := next(ctx)
		if fenced {
			return line, err
		}
		var kept []byte
		_, fenced, kept = splitThemeReplies([]byte(line))
		return string(kept), err
	}
	return light, read, nil
}
