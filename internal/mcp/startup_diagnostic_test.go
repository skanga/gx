package mcp

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestStartupDiagnosticTail(t *testing.T) {
	var capture startupOutput
	code := 7
	capture.exitCode = &code
	capture.Write([]byte(strings.Repeat("x", 2*startupTail)))
	capture.Write([]byte("\nnpm error code E401\ntoken=private\n\x1b[31mconfigured-value\n"))
	if len(capture.stderr) > startupTail {
		t.Fatal("unbounded stderr")
	}
	err := capture.finish(io.ErrUnexpectedEOF, map[string]string{"KEY": "configured-value"})
	text := err.Error()
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(text, "exited with code 7") || !strings.Contains(text, "npm error code E401") || strings.Contains(text, "private") || strings.Contains(text, "configured-value") || strings.Contains(text, "\x1b") || strings.Contains(text, "xxxxx") {
		t.Fatal(text)
	}
	capture.Write([]byte("discard after startup"))
	if len(capture.stderr) != 0 {
		t.Fatal("retained stderr after startup")
	}
}

func TestStartupDiagnosticTransports(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("requires POSIX shell")
	}
	for _, tc := range []struct{ name, command, want string }{
		{"exit", `echo first >&2; echo second >&2; echo third >&2; echo fourth >&2; exit 7`, `its process exited with code 7; its last stderr lines: "second / third / fourth"`},
		{"banner", `echo "Server started on stdio"; while read -r line; do :; done`, `it refused or never answered gx's initialize request; it wrote "Server started on stdio" instead of MCP`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s := Server{Name: "fixture", Transport: "stdio", argv: []string{"/bin/sh", "-c", tc.command}, timeout: 300}
			dir := t.TempDir()
			_, err := startServer(ctx, dir, dir, &s, false, 0)
			check := func(err error) {
				t.Helper()
				if err == nil || err.Error() != tc.want || !strings.Contains(s.failureMessage(err), tc.want) || errors.Is(err, context.DeadlineExceeded) != (tc.name == "banner") {
					t.Fatalf("startup: %v", err)
				}
			}
			check(err)
			owner := sharedOwner{servers: map[[32]byte]*ownedServer{}}
			server, peer := net.Pipe()
			done := make(chan struct{})
			go func() { defer close(done); owner.serve(server) }()
			client := sharedConnection(peer, attachment{Launch: stdioLaunch(dir, &s), Name: s.Name, Startup: startupTimeout(&s)})
			err = client.withContext(ctx, func() error { _, _, err := client.attach(); return err })
			client.close()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("owner did not finish")
			}
			check(err)
		})
	}
}
