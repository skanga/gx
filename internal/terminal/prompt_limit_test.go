package terminal

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestLimitedPromptLines(t *testing.T) {
	r := NewLimitedPromptReader(strings.NewReader("abcd\r\nxy\nabcd"), 4)
	for _, want := range []string{"abcd", "xy", "abcd"} {
		got, err := r(context.Background())
		if got != want || err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("read %q: %v", got, err)
		}
	}
	r = NewLimitedPromptReader(strings.NewReader(strings.Repeat("sensitive", 8192)), 16)
	if got, err := r(context.Background()); got != "" || err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("unbounded prompt input")
	}
}
