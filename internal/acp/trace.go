package acp

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type editorTrace struct {
	file   *os.File
	out    io.Writer
	scopes []string
}

func openTrace(opts Options) editorTrace {
	var trace editorTrace
	var path string
	if opts.LogFile != nil {
		path = *opts.LogFile
	} else {
		path = strings.TrimSpace(os.Getenv("GX_TRACE_LOG"))
		if path == "" && traceEnabled("GX_TRACE") && opts.Storage != "" {
			path = filepath.Join(opts.Storage, "logs", "trace.log")
		}
		if traceEnabled("GX_TRACE_STDERR") {
			trace.out = os.Stderr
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
	if trace.out != nil {
		trace.out = io.MultiWriter(trace.out, f)
	} else {
		trace.out = f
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

func (t editorTrace) close() {
	if t.file != nil {
		t.file.Close()
	}
}
func (t editorTrace) line(scope, format string, args ...any) {
	if t.out != nil && (len(t.scopes) == 0 || slices.Contains(t.scopes, scope)) {
		fmt.Fprintf(t.out, "%d [%s] %s\n", time.Now().UnixMilli(), scope, fmt.Sprintf(format, args...))
	}
}
