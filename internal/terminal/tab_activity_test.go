package terminal

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Environment combinations from fx's OSC 9;4 capability tests.
func TestTabProgressCapabilities(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.2.0"}, true},
		{map[string]string{"TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.3.1-arch2"}, true},
		{map[string]string{"TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "main+abc123"}, true},
		{map[string]string{"TERM": "xterm-ghostty"}, true},
		{map[string]string{"TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.1.3"}, false},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "3.6.6"}, true},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "3.6.9beta1"}, true},
		{map[string]string{"LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.7.0"}, true},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "3.6.5"}, false},
		{map[string]string{"TERM_PROGRAM": "iTerm.app"}, false},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "nightly"}, false},
		{map[string]string{"TERM_PROGRAM": "kitty", "TERM_PROGRAM_VERSION": "0.38.0"}, true},
		{map[string]string{"TERM_PROGRAM": "kitty", "TERM_PROGRAM_VERSION": "0.40.1"}, true},
		{map[string]string{"KITTY_WINDOW_ID": "1", "TERM_PROGRAM_VERSION": "0.38.0"}, true},
		{map[string]string{"TERM_PROGRAM": "kitty", "TERM_PROGRAM_VERSION": "0.37.0"}, false},
		{map[string]string{"TERM_PROGRAM": "kitty", "TERM_PROGRAM_VERSION": "0.37.9"}, false},
		{map[string]string{"KITTY_WINDOW_ID": "1", "TERM_PROGRAM_VERSION": "0.37.0"}, false},
		{map[string]string{"TERM_PROGRAM": "kitty"}, false},
		{map[string]string{"TERM_PROGRAM": "kitty", "TERM_PROGRAM_VERSION": "nightly"}, false},
		{map[string]string{"KITTY_WINDOW_ID": "1"}, false},
		{map[string]string{"TERM": "xterm-kitty"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20250210-012623-44866cc1"}, true},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20260715-162330-31c758f1"}, true},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20250301.120000.abcdef12"}, true},
		{map[string]string{"WEZTERM_EXECUTABLE": "/usr/bin/wezterm", "TERM_PROGRAM_VERSION": "20250210-012623-44866cc1"}, true},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20240203-110809-5046fc22"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20250209-182622-00000000"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "nightly"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "202502100"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20251301-000000-deadbeef"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20250200-000000-deadbeef"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20250210abc"}, false},
		{map[string]string{"WEZTERM_EXECUTABLE": "/usr/bin/wezterm"}, false},
		{map[string]string{"WT_SESSION": "guid-123"}, true},
		{map[string]string{"ConEmuANSI": "ON"}, true},
		{map[string]string{"ConEmuPID": "42"}, true},
		{map[string]string{"TERM_PROGRAM": "vscode"}, true},
		{map[string]string{"TERM_PROGRAM": "vscode", "KITTY_WINDOW_ID": "1"}, true},
		{map[string]string{"TERM_PROGRAM": "vscode", "WEZTERM_EXECUTABLE": "/usr/bin/wezterm"}, true},
		{map[string]string{"TERM_PROGRAM": "Apple_Terminal", "TERM_PROGRAM_VERSION": "453.1", "KITTY_WINDOW_ID": "1"}, false},
		{map[string]string{"TERM_PROGRAM": "Apple_Terminal", "TERM_PROGRAM_VERSION": "20260101", "WEZTERM_EXECUTABLE": "/usr/bin/wezterm"}, false},
		{map[string]string{"VTE_VERSION": "7900"}, true},
		{map[string]string{"VTE_VERSION": "7800"}, false},
		{map[string]string{"TERM": "xterm-kitty", "KITTY_WINDOW_ID": "1", "TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.2.3"}, false},
		{map[string]string{"TERM": "xterm-kitty", "KITTY_WINDOW_ID": "1", "TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "3.6.6", "LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.6.6"}, false},
		{map[string]string{"TERM": "xterm-kitty", "KITTY_WINDOW_ID": "1", "TERM_PROGRAM": "vscode", "TERM_PROGRAM_VERSION": "1.106.0"}, false},
		{map[string]string{"TERM": "xterm-kitty", "KITTY_WINDOW_ID": "1", "WT_SESSION": "guid-123"}, false},
		{map[string]string{"TERM": "xterm-kitty", "ConEmuANSI": "ON"}, false},
		{map[string]string{"TERM": "xterm-kitty", "TERM_PROGRAM": "kitty", "TERM_PROGRAM_VERSION": "0.37.0", "WT_SESSION": "guid-123"}, false},
		{map[string]string{"TERM": "xterm-kitty", "TERM_PROGRAM": "kitty", "TERM_PROGRAM_VERSION": "0.40.1"}, true},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20240203-110809-5046fc22", "WT_SESSION": "guid-123"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20240203-110809-5046fc22", "ConEmuPID": "42"}, false},
		{map[string]string{"TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20250210-073644-874750e3", "WT_SESSION": "guid-123"}, true},
		{map[string]string{"TERM": "xterm-ghostty", "TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.3.1", "KITTY_WINDOW_ID": "1"}, true},
		{map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "vscode", "KITTY_WINDOW_ID": "1"}, true},
		{map[string]string{"TERM": "xterm-256color", "WT_SESSION": "guid-123"}, true},
		{map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "vscode", "TERM_PROGRAM_VERSION": "1.106.0", "LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.6.6"}, true},
		{map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "vscode", "TERM_PROGRAM_VERSION": "1.106.0", "LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.5.0"}, true},
		{map[string]string{"TERM_PROGRAM": "Apple_Terminal", "TERM_PROGRAM_VERSION": "453.1", "LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.5.0"}, false},
		{map[string]string{"TERM_PROGRAM": "Apple_Terminal", "TERM_PROGRAM_VERSION": "453.1", "LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.6.6"}, false},
		{map[string]string{"TERM_PROGRAM": "WarpTerminal", "LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.6.6"}, false},
		{map[string]string{"TERM_PROGRAM": "WarpTerminal", "VTE_VERSION": "7900"}, false},
		{map[string]string{"TERM_PROGRAM": "WarpTerminal", "WT_SESSION": "guid-123"}, false},
		{map[string]string{"TERM_PROGRAM": "WarpTerminal", "ConEmuANSI": "ON"}, false},
		{map[string]string{"TERM_PROGRAM": "rex", "TERM_PROGRAM_VERSION": "0.1.0-preview.25", "WT_SESSION": "guid-123"}, false},
		{map[string]string{"TERM": "xterm-ghostty", "TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "3.5.0"}, false},
		{map[string]string{"TERM": "xterm-ghostty", "TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.1.3", "WT_SESSION": "guid-123"}, false},
		{map[string]string{"TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.1.3", "VTE_VERSION": "8000"}, false},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.6.6"}, true},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "LC_TERMINAL_VERSION": "3.6.6"}, false},
		{map[string]string{"TERM": "xterm-256color", "WT_SESSION": "guid-123"}, true},
		{map[string]string{"TERM": "xterm-ghostty"}, true},
		{map[string]string{"LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.6.6"}, true},
		{map[string]string{"LC_TERMINAL": "iTerm2", "LC_TERMINAL_VERSION": "3.5.0"}, false},
		{map[string]string{"VTE_VERSION": "7900"}, true},
		{map[string]string{}, false},
		{map[string]string{"TERM": "xterm-256color"}, false},
		{map[string]string{"TERM_PROGRAM": "Apple_Terminal"}, false},
		{map[string]string{"TERM_PROGRAM": "WarpTerminal"}, false},
		{map[string]string{"TERM": "dumb", "TERM_PROGRAM": "ghostty"}, false},
		{map[string]string{"TERM": "tmux-256color", "TERM_PROGRAM": "ghostty"}, false},
		{map[string]string{"TERM": "screen-256color", "TERM_PROGRAM": "ghostty"}, false},
		{map[string]string{"TMUX": "/tmp/tmux-1000/default,1,0", "TERM_PROGRAM": "ghostty"}, false},
		{map[string]string{"STY": "1234.pts-0", "TERM_PROGRAM": "ghostty"}, false},
		{map[string]string{"ZELLIJ": "0", "TERM_PROGRAM": "ghostty"}, false},
	} {
		if got := supportsTabProgress(func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%v: got %t", tc.env, got)
		}
	}
}

func TestTabActivity(t *testing.T) {
	now := time.Unix(123, 0)
	a := tabActivity{base: "abc", progress: true}
	test := func(seconds int, s tabState, title, progress string) {
		t.Helper()
		got, _ := a.update(now.Add(time.Duration(seconds)*time.Second), s)
		want := progress
		if title != "" {
			want = "\x1b]0;" + title + "\x1b\\" + progress
		}
		if got != want {
			t.Fatalf("%ds: %q want %q", seconds, got, want)
		}
	}
	test(0, tabIdle, "abc", "")
	test(0, tabWorking, "⠋ abc", "\x1b]9;4;3;0\x1b\\")
	test(0, tabWorking, "", "")
	test(1, tabWorking, "⠸ abc", "")
	a.base = "new"
	test(1, tabWorking, "⠸ new", "")
	test(2, tabWorking, "⠴ new", "")
	test(3, tabWorking, "⠇ new", "")
	test(4, tabWorking, "⠋ new", "")
	test(5, tabWorking, "⠸ new", "\x1b]9;4;3;0\x1b\\")
	test(5, tabBlocked, "? new", "\x1b]9;4;4;100\x1b\\")
	test(10, tabBlocked, "", "\x1b]9;4;4;100\x1b\\")
	test(11, tabFailed, "✗ new", "\x1b]9;4;2;100\x1b\\")
	test(17, tabFailed, "", "")
	test(18, tabIdle, "new", clearProgress)
	base := tabBase("safe\x07\x1b\u009b"+strings.Repeat("世", 60), "")
	if !strings.HasPrefix(base, "gx / safe世") || !strings.HasSuffix(base, "...") || len(base) > 124 || !utf8.ValidString(base) {
		t.Fatal(base)
	}
}
