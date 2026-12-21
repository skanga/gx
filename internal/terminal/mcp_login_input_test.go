package terminal

import (
	"context"
	"strings"
	"testing"
)

func TestLoginInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := loginInput{lines: make(chan string, 4)}
	p.input(inputEvent{pasted: true, line: strings.Repeat("x", 1<<15)})
	p.input(inputEvent{key: '\r'})
	p.input(inputEvent{pasted: true, line: "http://localhost/callback?code=é"})
	p.input(inputEvent{key: 127})
	p.input(inputEvent{key: '1'})
	p.input(inputEvent{key: '\r'})
	line, err := p.read(ctx)
	if line != "http://localhost/callback?code=1" || err != nil {
		t.Fatal("incorrect edited callback", err)
	}
	p.input(inputEvent{submit: true, line: "cooked"})
	if line, err := p.read(ctx); line != "cooked" || err != nil {
		t.Fatal("incorrect line-mode reply", err)
	}
	cancel()
	if _, err := p.read(ctx); err != context.Canceled {
		t.Fatal("reader did not cancel", err)
	}
}

func TestLoginCommandTargets(t *testing.T) {
	p := loginInput{commands: make(chan string, 4), lines: make(chan string, 4)}
	p.input(inputEvent{submit: true, line: "/mcp logout 'two words'"})
	p.input(inputEvent{submit: true, line: "/mcp remove two words"})
	p.input(inputEvent{submit: true, line: "/mcp remove 'unterminated"})
	p.input(inputEvent{submit: true, pasted: true, line: "/mcp remove 'two words'"})
	p.input(inputEvent{submit: true, line: "/mcp list --json"})
	if len(p.commands) != 2 || <-p.commands != "/mcp logout two words" || <-p.commands != "/mcp list --json" {
		t.Fatal("incorrect command dispatch")
	}
	if len(p.lines) != 1 || <-p.lines != "/mcp remove 'two words'" {
		t.Fatal("pasted input was interpreted as a command")
	}
}
