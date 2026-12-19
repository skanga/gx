package terminal

import (
	"strings"
	"testing"
)

func TestCommandReviewFollowsTerminalSize(t *testing.T) {
	r := commandReview{command: strings.Repeat("printf '%s' example ", 40)}
	if r.needsScreen(100, 32) || !r.needsScreen(24, 12) || r.needsScreen(100, 32) {
		t.Fatal("single-line command did not reflow with the terminal")
	}
	r = commandReview{command: "pwd"}
	if r.needsScreen(80, 24) {
		t.Fatal("short command should fit inline")
	}
}

func TestCommandReviewPreservesShellLines(t *testing.T) {
	r := commandReview{command: projectCommand("printf '\\x0a'\n\nprintf '\x1b[31m'\r\n")}
	r.layout(80)
	want := "printf '\\x0a'\n\nprintf '\\x1b[31m'\\x0d\n"
	if got := strings.Join(r.rows, "\n"); got != want {
		t.Fatalf("command rows %q, want %q", got, want)
	}
}

func TestCommandReviewHintFitsNarrowTerminal(t *testing.T) {
	for _, width := range []int{40, 60, 100} {
		menu := newApprovalMenu("shell")
		menu.setFeedback = func(string) {}
		hint := menu.decisionHint(width, true)
		if blockWidth(hint) > width || !strings.Contains(hint, "Enter confirm") || !strings.Contains(hint, "Esc cancel") || strings.Contains(hint, "wheel scroll") != (width >= 60) {
			t.Errorf("width %d: %q", width, hint)
		}
	}
}

func TestCommandReviewInlineFitBoundary(t *testing.T) {
	r := commandReview{command: "1234567890abcdef"}
	if !r.needsScreen(19, 10) || r.needsScreen(20, 10) {
		t.Fatal("inline command must use all columns after its prompt")
	}
}
