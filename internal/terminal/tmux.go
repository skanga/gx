package terminal

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// Called while the foreground pane owns the output lock, immediately before
// writing the reset frame. The preliminary clear is for the tmux server.
func (t *Terminal) clearTmuxHistory(out *os.File) {
	pane := os.Getenv("TMUX_PANE")
	if os.Getenv("TMUX") == "" || len(pane) < 2 || pane[0] != '%' {
		return
	}
	if _, err := strconv.ParseUint(pane[1:], 10, 64); err != nil {
		return
	}
	if _, err := out.WriteString("\x1b[0m\x1b[2J\x1b[3J\x1b[H"); err != nil {
		t.frameTrace.Line("resize", "tmux_clear_screen_failed pane=%s", pane)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for attempt := 0; attempt < 5; attempt++ {
		cmd := exec.CommandContext(ctx, "tmux", "capture-pane", "-p", "-t", pane)
		cmd.WaitDelay = 100 * time.Millisecond
		screen, err := cmd.Output()
		if err != nil {
			t.frameTrace.Line("resize", "tmux_clear_screen_check_failed pane=%s", pane)
			break
		}
		if len(bytes.Trim(screen, " \t\r\n")) == 0 {
			break
		}
		if attempt == 4 {
			t.frameTrace.Line("resize", "tmux_clear_screen_timeout pane=%s", pane)
		} else {
			time.Sleep(5 * time.Millisecond)
		}
	}
	// tmux checks the mode when executing the command. A separate mode query
	// could race the user entering copy-mode or opening the tree chooser.
	cmd := exec.CommandContext(ctx, "tmux", "run-shell", "-C", "-t", pane, "#{?pane_in_mode,,clear-history -t #{pane_id}}")
	if err := cmd.Run(); err != nil {
		t.frameTrace.Line("resize", "tmux_clear_history_failed pane=%s", pane)
		return
	}
	t.frameTrace.Line("resize", "tmux_clear_history_complete pane=%s", pane)
}
