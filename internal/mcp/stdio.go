package mcp

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/subprocess"
)

func openStdio(parent context.Context, cwd string, s *Server) (*connection, error) {
	cmd := exec.CommandContext(parent, s.argv[0], s.argv[1:]...)
	subprocess.Configure(cmd)
	cmd.Dir = cwd
	if s.cwd != "" {
		cmd.Dir = s.cwd
		if !filepath.IsAbs(cmd.Dir) {
			cmd.Dir = filepath.Join(cwd, cmd.Dir)
		}
	}
	cmd.Env = []string{}
	for _, k := range []string{"HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER", "SystemRoot"} {
		if v, ok := os.LookupEnv(k); ok && !strings.HasPrefix(v, "()") {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	for k, v := range s.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	interrupt := func() { output.Close(); input.Close() }
	if err = cmd.Start(); err != nil {
		interrupt()
		return nil, err
	}
	closeConn := func() {
		input.Close()
		timer := time.AfterFunc(250*time.Millisecond, func() { cmd.Cancel() })
		cmd.Wait()
		timer.Stop()
		output.Close()
	}
	lines := bufio.NewScanner(output)
	lines.Buffer(make([]byte, 4096), 4<<20)
	c := &connection{rpcClient: &rpcClient{lines: lines, in: input}, close: closeConn, interrupt: interrupt}
	return c, nil
}
