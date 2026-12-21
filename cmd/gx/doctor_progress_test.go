package main

import (
	"strings"
	"testing"
)

func TestDoctorProgress(t *testing.T) {
	for _, tc := range []struct {
		provider string
		servers  int
		gh       bool
		width    int
		want     string
	}{
		{"", 0, false, 120, ""},
		{"ChatGPT", 0, false, 120, "checking ChatGPT (up to 5 s)..."},
		{"", 1, false, 30, "checking 1 MCP server (up to "},
		{"", 2, true, 120, "checking 2 MCP servers and gh (up to 5 s)..."},
		{"AI Gateway", 3, true, 120, "checking AI Gateway, 3 MCP servers, and gh (up to 5 s)..."},
	} {
		var out strings.Builder
		p := doctorProgress{out: &out, width: tc.width, erase: true}
		p.wait(tc.provider, tc.servers, tc.gh)
		p.clear()
		p.clear()
		want := tc.want
		if want != "" {
			want += "\n\x1b[1A\x1b[2K"
		}
		if got := out.String(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestDoctorProgressClearsSessionAndWaitRows(t *testing.T) {
	var out strings.Builder
	p := doctorProgress{out: &out, erase: true}
	p.wait("", 1, false)
	p.sessions(1, 2)
	p.sessions(2, 2)
	p.clear()
	const want = "checking 1 MCP server (up to 5 s)...\nchecking saved sessions (1 of 2)...\r\x1b[2Kchecking saved sessions (2 of 2)...\r\x1b[2K\x1b[1A\x1b[2K"
	if out.String() != want {
		t.Fatalf("got %q", out.String())
	}
	out.Reset()
	p.erase = false
	p.wait("", 1, false)
	p.sessions(1, 1)
	p.clear()
	if out.String() != "checking 1 MCP server (up to 5 s)...\n" {
		t.Fatalf("dumb terminal: %q", out.String())
	}
}
