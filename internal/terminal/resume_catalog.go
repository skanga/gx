package terminal

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"gx/internal/session"
)

type resumeSource struct{ storage, repo, active string }
type resumeCatalogPage struct {
	source  resumeSource
	rows    []session.Summary
	partial bool
	err     error
}

// At most one scan runs at a time. Its two buffered deliveries can finish even
// when the picker has already closed. Only the UI loop touches picker state.
type resumeCatalogLoader struct {
	async  bool
	owner  *sessionPicker
	cancel context.CancelFunc
	result <-chan resumeCatalogPage
	cached resumeCatalogPage
	loaded time.Time
}

func (l *resumeCatalogLoader) request(p *sessionPicker) {
	if p.resumeLoaded.IsZero() && !l.loaded.IsZero() && l.cached.source == p.resumeSource {
		p.resumeLoaded = l.loaded
		p.replaceResumeRows(l.cached.rows)
	}
	if time.Since(p.resumeLoaded) <= 5*time.Second || l.result != nil {
		return
	}
	p.resumeLoadError = nil
	src := p.resumeSource
	if !l.async {
		rows, err := session.AllSummaries(src.storage, src.repo)
		l.receive(p, resumeCatalogPage{source: src, rows: rows, err: err})
		return
	}
	result := make(chan resumeCatalogPage, 2)
	ctx, cancel := context.WithCancel(context.Background())
	l.owner, l.cancel = p, cancel
	l.result = result
	go func() {
		rows, err := session.PickerSummaries(ctx, src.storage, src.repo, func(first []session.Summary) {
			result <- resumeCatalogPage{source: src, rows: first, partial: true}
		})
		result <- resumeCatalogPage{source: src, rows: rows, err: err}
	}()
}

// Keep the channel until the worker finishes so reopening never starts
// a second scan. A new picker has a distinct identity even in the same repo.
func (l *resumeCatalogLoader) cancelUnlessCurrent(p *sessionPicker) {
	if l.cancel != nil && l.owner != p {
		l.cancel()
	}
}

func (l *resumeCatalogLoader) receive(p *sessionPicker, page resumeCatalogPage) bool {
	active := p != nil && p.label == "Resume"
	current := active && (l.owner == nil || l.owner == p) && page.source == p.resumeSource
	if !page.partial {
		if l.cancel != nil {
			l.cancel()
		}
		l.owner, l.cancel, l.result = nil, nil, nil
	}
	if !current {
		if active && !page.partial {
			l.request(p)
		}
		return false
	}
	if page.err != nil {
		p.selected = min(p.selected, max(0, len(p.items)-1))
		p.resumeLoadError = page.err
		return true
	}
	if page.partial && !p.resumeLoaded.IsZero() {
		return false
	}
	if !page.partial {
		l.cached = page
		l.loaded = time.Now()
		p.resumeLoaded = l.loaded
	}
	p.replaceResumeRows(page.rows)
	return true
}

func (p *sessionPicker) resumeStateText() string {
	if p.resumeLoadError != nil && p.resumeLoaded.IsZero() {
		return "Unable to load sessions."
	}
	if p.resumeLoaded.IsZero() && p.resumeLoader != nil && p.resumeLoader.result != nil {
		return "Loading sessions…"
	}
	return "No sessions found."
}

func (p *sessionPicker) selectResumeScope() {
	p.all = p.localRows
	if p.allWorkspaces {
		p.all = p.globalRows
	}
}

func (p *sessionPicker) replaceResumeRows(rows []session.Summary) {
	selected := ""
	if p.selected >= 0 && p.selected < len(p.items) {
		selected = p.items[p.selected].id
	}
	count := len(p.items)
	waitingForMore := count > 0 && p.selected == count
	p.localRows = p.localRows[:0]
	p.globalRows = p.globalRows[:0]
	for i := range rows {
		s := &rows[i]
		if s.ID == p.resumeSource.active {
			continue
		}
		item := pickerItem{text: resumeLabel(s.Title), id: s.ID, savedSession: s}
		if s.Workspace == p.resumeSource.repo {
			p.localRows = append(p.localRows, item)
		}
		item.text += "  [" + resumeLabel(filepath.Base(resumeWorkspace(s))) + "]"
		p.globalRows = append(p.globalRows, item)
	}
	p.selectResumeScope()
	p.items = nil
	p.filterResume(p.query)
	index := slices.IndexFunc(p.resumeMatches, func(item pickerItem) bool { return item.id == selected })
	count = min(len(p.resumeMatches), max(count, len(p.items), index+1))
	p.items = p.resumeMatches[:count]
	if waitingForMore && p.selected >= len(p.items) && p.hasMoreSessions() {
		p.loadResumePage()
	}
	if index >= 0 {
		p.selected = index
	} else {
		p.resumeFailure = ""
		p.selected = max(0, min(p.selected, len(p.items)-1))
	}
}
