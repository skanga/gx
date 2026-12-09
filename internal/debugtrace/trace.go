package debugtrace

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type Trace struct {
	file   *os.File
	Out    io.Writer
	scopes []string
}

func Open(profile string, logFile *string) Trace {
	var trace Trace
	var path string
	if logFile != nil {
		path = *logFile
	} else {
		path = strings.TrimSpace(os.Getenv("GX_TRACE_LOG"))
		if path == "" && traceEnabled("GX_TRACE") && profile != "" {
			path = filepath.Join(profile, "logs", "trace.log")
		}
		if traceEnabled("GX_TRACE_STDERR") {
			trace.Out = os.Stderr
		}
		if scopes := strings.TrimSpace(os.Getenv("GX_TRACE_SCOPES")); scopes != "" {
			for _, scope := range strings.Split(scopes, ",") {
				trace.scopes = append(trace.scopes, strings.TrimSpace(scope))
			}
		}
	}
	if path == "" || os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return trace
	}
	if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
		return trace
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return trace
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return trace
	}
	if st.Size() > 2<<20 {
		_ = f.Truncate(0)
	}
	trace.file = f
	if trace.Out != nil {
		trace.Out = io.MultiWriter(trace.Out, f)
	} else {
		trace.Out = f
	}
	return trace
}

func traceEnabled(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func (t Trace) Close() {
	if t.file != nil {
		t.file.Close()
	}
}
func (t Trace) Line(scope, format string, args ...any) {
	if t.Out != nil && (len(t.scopes) == 0 || slices.Contains(t.scopes, scope)) {
		fmt.Fprintf(t.Out, "%d [%s] %s\n", time.Now().UnixMilli(), scope, fmt.Sprintf(format, args...))
	}
}

type contextKey struct{}

func WithContext(ctx context.Context, trace Trace) context.Context {
	return context.WithValue(ctx, contextKey{}, trace)
}

// Log reuses the host's configured destination. Standalone turns open the
// environment-selected destination only when they have a diagnostic to emit.
func Log(ctx context.Context, profile, scope, format string, args ...any) {
	t, ok := ctx.Value(contextKey{}).(Trace)
	if !ok {
		t = Open(profile, nil)
		defer t.Close()
	}
	t.Line(scope, format, args...)
}
