// Browser terminals receive bytes and dimensions directly from their host.
package terminal

import (
	"context"
	"errors"
	"io"
	"os"
)

var watchedSignals = []os.Signal{os.Interrupt}

func resized(os.Signal) bool                                                           { return false }
func stopForJobControl() error                                                         { return nil }
func readNativeConsole(io.Reader, func(inputEvent) bool) bool                          { return false }
func waitTerminalInput(*os.File) error                                                 { return nil }
func terminalPromptReader(*os.File, []byte, int) func(context.Context) (string, error) { return nil }
func hideInputEcho(*os.File) (func(), error) {
	return nil, errors.New("browser input has no terminal driver")
}
func ProbePromptBackground(_ context.Context, in *os.File, _ io.Writer) (*bool, func(context.Context) (string, error), error) {
	return nil, NewPromptReader(in), nil
}

func exitHangup() error { return io.EOF }
