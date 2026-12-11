package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
)

type resumeTape struct {
	data       bytes.Buffer
	largest    int
	brokenUTF8 bool
}

func (t *resumeTape) Write(p []byte) (int, error) {
	t.brokenUTF8 = t.brokenUTF8 || !utf8.Valid(p)
	t.largest = max(t.largest, len(p))
	return t.data.Write(p)
}

func TestResumeLargeAssistantTranscript(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	s := session.NewEphemeral(t.TempDir())
	var history strings.Builder
	for i := 0; i < 40000; i++ {
		fmt.Fprintf(&history, "history %05d %s\n", i, strings.Repeat("ab", 60))
	}
	history.WriteString(strings.Repeat("界", 75000) + "\n")
	reply := strings.TrimSuffix(history.String(), "\n")
	if err := s.Append(model.Message{Role: "assistant", Content: reply}); err != nil {
		t.Fatal(err)
	}
	var tape resumeTape
	term := Terminal{Out: &tape, raw: true, Host: &HostTerminal{Size: func() (int, int) { return 100, 40 }}, Agent: &agent.Agent{Session: s}}
	term.transcript()
	want := "assistant> " + strings.ReplaceAll(history.String(), "\n", "\r\n")
	if tape.data.String() != want {
		t.Fatalf("resumed transcript differs from saved rows (got %d bytes, want %d)", tape.data.Len(), len(want))
	}
	if tape.brokenUTF8 {
		t.Fatal("a terminal write split a UTF-8 character")
	}
	if tape.largest > 160*1024 {
		t.Fatalf("largest terminal write was %d bytes, want at most 160 KiB", tape.largest)
	}
}
