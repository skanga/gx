package terminal

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"gx/internal/model"
	"gx/internal/session"
)

func callLine(r model.CallRecord) string {
	line := fmt.Sprintf("%s · %s · %.1f s · %s", time.UnixMilli(r.AtMS).Local().Format("15:04:05"), r.Model, float64(r.ElapsedMS)/1000, r.Outcome)
	if r.Purpose == "compaction" {
		line += " · compaction"
	}
	if r.ServedModel != "" {
		line += " · served by " + r.ServedModel
	}
	if r.Failure != "" {
		line += " · " + r.Failure
	}
	if r.NextTry > 0 {
		line += fmt.Sprintf(" · retrying (try %d)", r.NextTry)
	}
	if r.RecoveredOn > 0 {
		line += fmt.Sprintf(" · recovered on try %d", r.RecoveredOn)
	}
	if r.Input != nil {
		line += fmt.Sprintf(" · %d input tokens", *r.Input)
	}
	if r.Output != nil {
		line += fmt.Sprintf(" · %d output tokens", *r.Output)
	}
	return line
}

type transcriptEntry struct {
	text      string
	assistant bool
}

func (e transcriptEntry) wrap(width int, complete bool) []string {
	text := clean(e.text)
	if e.assistant {
		var out strings.Builder
		md := NewMarkdownStream(&out, false, false, func() int { return width })
		md.Push(text)
		if complete {
			md.Finish()
		}
		text = "assistant> " + out.String()
	}
	var rows []string
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		rows = append(rows, wrapRows(line, width)...)
	}
	return rows
}

func transcriptEntries(messages []model.Message, operations []session.Operation) []transcriptEntry {
	var entries []transcriptEntry
	add := func(s string) { entries = append(entries, transcriptEntry{text: s}) }
	assistant := func(text string) { entries = append(entries, transcriptEntry{text: text, assistant: true}) }
	ops := make(map[string]session.Operation, len(operations))
	for _, op := range operations {
		ops[op.Call.ID] = op
	}
	var records []model.CallRecord
	steps, steering := 0, 0
	flush := func(text string, settledReply bool) {
		n := 0
		below := -1
		for n < len(records) && records[n].AfterSteps <= steps && records[n].AfterSteering <= steering {
			if records[n].ShowedText {
				below = n
			}
			n++
			if settledReply && records[n-1].Purpose == "turn" && records[n-1].Outcome == "completed" {
				break
			}
		}
		if below < 0 && n > 0 && records[n-1].Outcome != "failed" {
			below = n - 1
		}
		for i, r := range records[:n] {
			if i == below && text != "" {
				assistant(text)
				text = ""
			}
			add(callLine(r))
		}
		records = records[n:]
		if text != "" {
			assistant(text)
		}
	}
	for i, m := range messages {
		switch m.Role {
		case "user":
			flush("", false)
			steps, steering, records = 0, 0, m.ModelCalls
			add("user> " + m.Content)
		case "steering":
			flush("", false)
			steering++
			add("steering> " + m.Content)
		case "assistant", model.SummaryRequestRole:
			flush(m.Content, true)
			for _, call := range m.Calls {
				add("[" + call.Name + "] " + call.Arguments)
			}
			if len(m.Calls) > 0 {
				steps++
			}
		case "tool":
			op := ops[m.ToolCallID]
			label := op.Call.Name
			if label == "" {
				label = m.ToolCallID
			}
			if op.Status != "" && op.Status != "completed" {
				label += " " + op.Status
			}
			add("[" + label + " result] " + m.Content)
			if op.Edit != nil {
				add(session.FormatEdit(*op.Edit))
			}
		}
		for _, im := range m.Images {
			add("[image] " + im.Name)
		}
		if m.InterruptedReply != "" {
			flush(m.InterruptedReply, false)
			if i+1 == len(messages) || messages[i+1].Role != "steering" {
				add("[interrupted]")
			}
		}
	}
	flush("", false)
	return entries
}

type transcriptPager struct {
	revision           uint64
	entries            []transcriptEntry
	rows               []string
	starts             []int
	top, width, height int
	follow             bool
	lastFrame          string
	liveText           string
	liveRows           []string
}

func wrapRows(line string, width int) []string {
	b := blockWriter{width: width}
	b.writeCells(line)
	return strings.Split(b.out.String(), "\n")
}

func (p *transcriptPager) render(t *Terminal, k key) {
	w, h, err := term.GetSize(t.fd)
	if err != nil {
		w, h = 80, 24
	}
	w, h = max(1, w), max(1, h)
	body := max(1, h-2)
	revision, messages, ops := t.Agent.Session.TranscriptSince(p.revision)
	if revision != p.revision || w != p.width {
		line, within := 0, 0
		if len(p.starts) > 0 && !p.follow {
			line, _ = slices.BinarySearch(p.starts, p.top+1)
			line = max(0, line-1)
			within = p.top - p.starts[line]
		}
		entries := p.entries
		if revision != p.revision {
			entries = transcriptEntries(messages, ops)
			p.revision = revision
		}
		// Retain the rendered prefix when a tool finishes or a new message arrives.
		keep := 0
		if w == p.width {
			for keep < min(len(entries), len(p.entries)) && entries[keep] == p.entries[keep] {
				keep++
			}
		}
		if keep < len(p.starts) {
			clear(p.rows[p.starts[keep]:])
			p.rows = p.rows[:p.starts[keep]]
		}
		p.starts = p.starts[:keep]
		for _, entry := range entries[keep:] {
			p.starts = append(p.starts, len(p.rows))
			p.rows = append(p.rows, entry.wrap(w, true)...)
		}
		p.entries = entries
		if line < len(p.starts) {
			limit := len(p.rows)
			if line+1 < len(p.starts) {
				limit = p.starts[line+1]
			}
			p.top = min(limit-1, p.starts[line]+within)
		}
	}
	t.mu.Lock()
	liveText := ""
	if live := t.activeReply; live != nil {
		liveText = live.source.String()
	}
	t.mu.Unlock()
	if liveText != p.liveText || w != p.width {
		p.liveText = liveText
		p.liveRows = nil
		if liveText != "" {
			p.liveRows = (transcriptEntry{text: liveText, assistant: true}).wrap(w, false)
		}
	}
	count := len(p.rows) + len(p.liveRows)
	last := max(0, count-body)
	if p.follow {
		p.top = last
	}
	switch k {
	case up, wheelUp:
		p.top -= 3
	case down, wheelDown:
		p.top += 3
	case pageUp:
		p.top -= body
	case pageDown:
		p.top += body
	case home:
		p.top = 0
	case end:
		p.top = last
	}
	p.top = min(last, max(0, p.top))
	p.follow = p.top == last
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	b.WriteString(wrapRows("Full transcript", w)[0])
	for i := p.top; i < min(count, p.top+body); i++ {
		var s string
		if i < len(p.rows) {
			s = p.rows[i]
		} else {
			s = p.liveRows[i-len(p.rows)]
		}
		if h > 1 {
			b.WriteString("\r\n")
			b.WriteString(s)
		}
	}
	if h > 2 {
		fmt.Fprintf(&b, "\x1b[%d;1H%s", h, wrapRows("↑/↓ scroll · PgUp/PgDn page · Ctrl+O or Esc close", w)[0])
	}
	frame := b.String()
	if frame != p.lastFrame || p.width != w || p.height != h || k == 12 {
		_ = t.writeControl(frame)
		p.lastFrame = frame
	}
	p.width, p.height = w, h
}

func (t *Terminal) openTranscript() {
	t.hide()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.viewerOpen = true
	fmt.Fprint(t.Out, "\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h")
}

func (t *Terminal) closeTranscript() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.viewerOpen {
		return
	}
	t.viewerOpen = false
	fmt.Fprint(t.Out, "\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[?1049l")
	t.printLocked(t.viewerOutput.String())
	t.viewerOutput.Reset()
}
