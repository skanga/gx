package terminal

import (
	"bytes"
	"testing"
)

func TestStatsCompletionAndInstanceOutput(t *testing.T) {
	var composer composer
	composer.set("/stats")
	composer.slash.update(&composer)
	composer.slashKey('\t')
	if got := string(composer.text); got != "/stats" {
		t.Fatalf("completed /stats to %q", got)
	}

	var screen bytes.Buffer
	term := &Terminal{}
	host := &instanceHost{out: &screen}
	instance := &terminalInstance{host: host, rendered: &term.counters}
	term.Out = instance
	term.print("hidden")
	host.active = instance
	term.print("visible")
	term.command("/stats")
	want := "visible* stats: ansi_bytes=7, redraws=0, debounced_resizes=0, footer_updates=0, stream_chunks=0\n"
	if screen.String() != want {
		t.Errorf("screen = %q, want %q", screen.String(), want)
	}
}
