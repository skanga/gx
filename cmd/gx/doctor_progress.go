package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"gx/internal/terminal"
)

// Let doctor cancel and reap its checks before main restores signal delivery.
func runDoctor(run func(context.Context) error) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	go func() {
		select {
		case sig := <-signals:
			cancel(terminal.ExitSignal(sig.(syscall.Signal)))
		case <-ctx.Done():
		}
	}()
	err := run(ctx)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

type doctorProgress struct {
	out               io.Writer
	width             int
	erase, open, line bool
}

func newDoctorProgress(json bool) *doctorProgress {
	p := &doctorProgress{}
	if !json && term.IsTerminal(os.Stderr.Fd()) {
		p.out = os.Stderr
		p.width, _, _ = term.GetSize(os.Stderr.Fd())
		p.erase = os.Getenv("TERM") != "dumb"
		if p.erase {
			p.write("checking gx setup...", true)
		}
	}
	return p
}

// All progress strings are ASCII. Leave the last column free to avoid wrapping.
func (p *doctorProgress) write(text string, newline bool) {
	if p.out == nil {
		return
	}
	if p.width > 0 {
		text = text[:min(len(text), p.width-1)]
	}
	if p.open {
		fmt.Fprint(p.out, "\r\x1b[2K")
	}
	if newline {
		fmt.Fprintln(p.out, text)
		p.line = true
	} else {
		fmt.Fprint(p.out, text)
		p.open = true
	}
}

func (p *doctorProgress) wait(provider string, servers int, gh bool) {
	p.clear()
	var parts []string
	if provider != "" {
		parts = append(parts, provider)
	}
	if servers > 0 {
		parts = append(parts, fmt.Sprintf("%d MCP %s", servers, plural(servers, "server")))
	}
	if gh {
		parts = append(parts, "gh")
	}
	if len(parts) == 0 {
		return
	}
	if len(parts) == 3 {
		parts = []string{parts[0] + ", " + parts[1] + ",", parts[2]}
	}
	p.write(fmt.Sprintf("checking %s (up to %d s)...", strings.Join(parts, " and "), doctorTimeout/time.Second), true)
}

func (p *doctorProgress) sessions(i, total int) {
	if p.erase {
		p.write(fmt.Sprintf("checking saved sessions (%d of %d)...", i, total), false)
	}
}

func (p *doctorProgress) clear() {
	if !p.erase {
		return
	}
	if p.open {
		fmt.Fprint(p.out, "\r\x1b[2K")
		p.open = false
	}
	if p.line {
		fmt.Fprint(p.out, "\x1b[1A\x1b[2K")
		p.line = false
	}
}
