package terminal

import "time"

// The inline prompt can start anywhere on the shell's screen. Ask the
// terminal for the painted caret row before mapping a click to a draft row.
func (t *Terminal) queryCursor(events <-chan inputEvent, pending *chan inputEvent) *screenPoint {
	if t.writeControl("\x1b[6n") != nil {
		return nil
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return nil
		case ev := <-events:
			if ev.cursorReport != nil {
				return ev.cursorReport
			}
			queueTerminalInput(pending, ev)
			if ev.eof {
				return nil
			}
		}
	}
}

func (c *composer) placeCursor(click, caret screenPoint) bool {
	row := draftRowAt(c.rows, c.cursor) + click.row - caret.row
	if row < c.visibleFirst || row > c.visibleLast {
		return false
	}
	prefix := c.rows[row].prefix
	if row == 0 {
		prefix = c.firstPrefixCells
	}
	c.clickRow(c.rows[row], click.column, prefix)
	return true
}

func (c *composer) clickRow(row draftRow, column, prefix int) {
	c.cursor = c.offsetAtColumn(row, max(0, column-1-prefix))
	c.selecting, c.movingVertically = false, false
	c.autoSpaceCursor = 0
	c.fileKey(27)
	c.inlineKey(27)
	c.slashKey(27)
}
