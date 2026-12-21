package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"gx/internal/model"
)

// startupOutput retains only a tail while the stdio handshake is pending.
// The process may continue writing stderr after startup.
type startupOutput struct {
	mu       sync.Mutex
	done     bool
	stderr   []byte
	banner   string
	exitCode *int
}

const startupTail = 4096

func (o *startupOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if !o.done {
		if n >= startupTail {
			o.stderr = append(o.stderr[:0], p[n-startupTail:]...)
		} else {
			if drop := len(o.stderr) + n - startupTail; drop > 0 {
				o.stderr = o.stderr[:copy(o.stderr, o.stderr[drop:])]
			}
			o.stderr = append(o.stderr, p...)
		}
	}
	return n, nil
}

func (o *startupOutput) unexpected(line []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.done && o.banner == "" {
		o.banner = string(line[:min(len(line), startupTail)])
	}
}

type startupDiagnostic struct {
	message string
	cause   error
}

func (e *startupDiagnostic) Error() string { return e.message }
func (e *startupDiagnostic) Unwrap() error { return e.cause }

func startupText(raw string, env map[string]string) string {
	text := strings.TrimSpace(raw)
	var values []string
	for key, value := range env {
		key = strings.ToLower(key)
		sensitive := strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") || strings.Contains(key, "key")
		if (sensitive || len(value) >= 8) && value != "" && strings.Contains(text, value) {
			values = append(values, value)
		}
	}
	if len(values) > 0 {
		// Prefer longer matches and never substitute into the redaction marker.
		slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
		var pairs []string
		for _, v := range values {
			pairs = append(pairs, v, "[redacted]")
		}
		text = strings.NewReplacer(pairs...).Replace(text)
	}
	text = model.RedactDiagnostic(text)
	return diagnosticName(text)
}

func (o *startupOutput) finish(err error, env map[string]string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.done = true
	defer func() { o.stderr = nil; o.banner = "" }()
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, errMessageTooLarge) {
		return err
	}
	var reason string
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		reason = initializeTimeout{}.Error()
	case o.exitCode != nil && startupDisconnect(err):
		reason = fmt.Sprintf("its process exited with code %d", *o.exitCode)
	default:
		return err
	}
	if o.banner != "" {
		reason += fmt.Sprintf("; it wrote %q instead of MCP", startupText(o.banner, env))
	}
	var lines []string
	for _, line := range bytes.Split(o.stderr, []byte{'\n'}) {
		if line = bytes.TrimSpace(line); len(line) > 0 {
			lines = append(lines, string(line))
		}
	}
	if len(lines) > 0 {
		tail := strings.Join(lines[max(0, len(lines)-3):], " / ")
		reason += fmt.Sprintf("; its last stderr lines: %q", startupText(tail, env))
	}
	return &startupDiagnostic{reason, err}
}

// A version negotiation error remains useful even if the server exits
// normally when gx closes its input.
func startupDisconnect(err error) bool {
	var pipe *os.PathError
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || (errors.As(err, &pipe) && pipe.Op == "write")
}
