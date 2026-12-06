//go:build linux || darwin

package terminal

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestWithdrawnPromptDiscardsPartialAnswer(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	read := NewPromptReader(slave)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	question, withdraw := context.WithCancel(ctx)
	defer withdraw()
	readDone := make(chan error, 1)
	go func() { _, err := read(question); readDone <- err }()
	if _, err := master.WriteString("stale"); err != nil {
		t.Fatal(err)
	}
	// Echo confirms the terminal driver owns the partial canonical line.
	echo := make(chan error, 1)
	go func() { var b [5]byte; _, err := io.ReadFull(master, b[:]); echo <- err }()
	select {
	case err := <-echo:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	withdraw()
	select {
	case err := <-readDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := master.WriteString("fresh\n"); err != nil {
		t.Fatal(err)
	}
	got, err := read(ctx)
	if err != nil || got != "fresh" {
		t.Fatalf("next prompt read %q, %v", got, err)
	}
}

func TestPromptBackgroundLateReply(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Deliver the tail only after canonical input has been restored.
	done := make(chan error, 1)
	go func() {
		query := make([]byte, len(backgroundQuery))
		_, err := io.ReadFull(master, query)
		if err == nil && string(query) != backgroundQuery {
			err = errors.New("unexpected background query")
		}
		if err == nil {
			_, err = master.WriteString("ans\x1b]11;rgb:fff/")
		}
		done <- err
	}()
	light, read, err := ProbePromptBackground(ctx, slave, slave)
	if err != nil || light != nil {
		t.Fatalf("probe: %v %v", light, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := master.WriteString("fff/fff\x07\x1b[?1;2cwer\nnext\n"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"answer", "next"} {
		if got, err := read(ctx); got != want || err != nil {
			t.Fatalf("read %q, %v; want %q", got, err, want)
		}
	}
}
