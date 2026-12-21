package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"gx/internal/gateway"
)

func TestLoginPickerReflow(t *testing.T) {
	rows := []string{"漢漢漢漢漢漢", "Second"}
	frame, old := loginPickerFrame(rows, 0, 20, nil)
	if frame != "\x1b[2K  › 1. 漢漢漢漢漢漢\r\n\x1b[2K    2. Second\r\n" {
		t.Fatalf("initial frame %q", frame)
	}
	// At eight columns the last column of the first physical row
	// cannot fit a double-width character. The old rows occupy five lines.
	frame, old = loginPickerFrame(rows, 1, 8, old)
	if frame != "\x1b[5A\r\x1b[J\x1b[2K    1.…\r\n\x1b[2K  › 2.…\r\n" {
		t.Fatalf("narrow frame %q", frame)
	}
	frame, _ = loginPickerFrame(rows, 0, 1, old)
	if !strings.HasSuffix(frame, "\x1b[2K\r\n\x1b[2K\r\n") {
		t.Fatalf("single column frame %q", frame)
	}
}

func TestTeamPromptUsesDefaultAtEndOfInput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err = w.WriteString("invalid\n"); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	prior := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = prior }()
	teams := []gateway.LoginTeam{{Name: "First", Slug: "first"}, {Name: "Second", Slug: "second", Current: true}}
	got, err := pickLoginTeam(context.Background(), teams, 1)
	if err != nil || got != 1 {
		t.Fatalf("selected %d: %v", got, err)
	}
}
