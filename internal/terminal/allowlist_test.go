package terminal

import (
	"testing"

	"gx/internal/profile"
)

func TestAllowlistChangeEscapesTerminalControls(t *testing.T) {
	for _, tc := range []struct {
		permission, pattern, want string
	}{
		{"bash", "make \u202ex", `added command: "make \u{202e}x" (scope=global)`},
		{"url", "https://h/\x1b[2J", `added url: "https://h/\x1b[2J" (scope=global)`},
		{"mcp_x\x1b]0;t\x07", "src/\u009b31m**", `added mcp allow mcp_x\x1b]0;t\x07: "src/\u{009b}31m**" (scope=global)`},
		{"read", "*", `added tool read: "*" (scope=global)`},
	} {
		rule := profile.Rule{Permission: tc.permission, Pattern: tc.pattern, Action: "allow"}
		if got := allowlistChange("global", "add", "", rule, 0); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
