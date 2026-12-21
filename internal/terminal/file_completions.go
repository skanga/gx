package terminal

import (
	"context"
	"slices"

	"gx/internal/workspace"
)

// Scanning and ranking run independently: a completed catalog stays searchable
// while the replacement is reading the filesystem. The terminal owns scheduling.
type fileCompletions struct {
	jobs, sendJob chan fileJob
	results       chan fileResult
	pending       fileJob
	cancelJob     context.CancelFunc

	scans, sendScan  chan *fileCatalog
	scanned          chan *fileCatalog
	scanning, loaded *fileCatalog
	cancelScan       context.CancelFunc
	rescan           bool

	// Recent queries against loaded can repaint on the keystroke while a new scan runs.
	recent []cachedFileQuery
}

type cachedFileQuery struct {
	name    string
	matches []fileMatch
}

func newFileCompletions(stop <-chan struct{}, raw bool) *fileCompletions {
	f := &fileCompletions{jobs: make(chan fileJob), results: make(chan fileResult), scans: make(chan *fileCatalog), scanned: make(chan *fileCatalog)}
	if raw {
		go fileWorker(stop, f.jobs, f.results)
		go func() {
			for {
				select {
				case <-stop:
					return
				case c := <-f.scans:
					if c.build() {
						select {
						case <-stop:
							return
						case <-c.ctx.Done():
						case f.scanned <- c:
						}
					}
				}
			}
		}()
	}
	return f
}

func (f *fileCompletions) stopJob() {
	if f.cancelJob != nil {
		f.cancelJob()
		f.cancelJob = nil
	}
	f.sendJob = nil
	f.pending = fileJob{}
}

func (f *fileCompletions) close() {
	if f.cancelScan != nil {
		f.cancelScan()
		f.cancelScan = nil
	}
	f.scanning = nil
	f.sendScan = nil
	f.rescan = false
	f.stopJob()
}

func (f *fileCompletions) startScan(roots []string) {
	ctx, cancel := context.WithCancel(context.Background())
	f.cancelScan = cancel
	f.scanning = &fileCatalog{ctx: ctx, roots: roots}
	f.sendScan = f.scans
}

// The catalog belongs to the interactive workspace, even when no mention is open.
func (f *fileCompletions) ensureScope(w *workspace.Workspace) bool {
	current := f.scanning
	if current == nil {
		current = f.loaded
	}
	if current != nil && current.roots[0] == w.Root && slices.Equal(current.roots[1:], w.AdditionalDirectories) {
		return false
	}
	f.close()
	f.loaded = nil
	f.recent = nil
	f.startScan(append([]string{w.Root}, w.AdditionalDirectories...))
	return true
}

func (f *fileCompletions) rank(p *filePicker) {
	f.stopJob()
	if p.query.prefix == "" && p.catalog == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.cancelJob = cancel
	f.pending = fileJob{ctx, p}
	f.sendJob = f.jobs
}

func (f *fileCompletions) update(c *composer, w *workspace.Workspace) {
	q, ok := composerFileQuery(c.text, c.cursor, w.Root)
	if !ok {
		c.files = nil
		f.stopJob()
		return
	}
	previous := c.files
	if previous != nil && previous.dismissed && previous.query.start == q.start {
		return
	}
	p := &filePicker{query: q}
	c.files = p
	if q.prefix != "" {
		f.stopJob()
		f.rank(p)
		return
	}

	changedScope := f.ensureScope(w)
	if !changedScope && (previous == nil || previous.query.prefix != "" || previous.query.start != q.start) {
		// If a scan has already started, a new mention may postdate some
		// directory reads. Publish that scan, then check once more.
		if f.scanning == nil {
			f.startScan(f.loaded.roots)
		} else if f.sendScan == nil {
			f.rescan = true
		}
	}
	p.catalog = f.loaded
	for _, cached := range f.recent {
		if q.name == cached.name {
			p.matches = cached.matches
			f.stopJob()
			return
		}
	}
	f.rank(p)
}

// Retry the lookup in place. A missing selection stays missing until the user
// navigates, even if the refreshed rows include a new entry at its old index.
func (f *fileCompletions) retry(c *composer) {
	p := *c.files
	c.files = &p
	f.stopJob()
	if p.query.prefix != "" {
		f.rank(&p)
		return
	}
	if f.scanning == nil {
		f.startScan(f.loaded.roots)
	} else if f.sendScan == nil {
		f.rescan = true
	}
}

// Keep the visible rows while the new catalog ranks the current query. Giving
// the replacement its own picker identity also discards late search replies.
func (f *fileCompletions) adopt(c *composer, catalog *fileCatalog) {
	if f.scanning != catalog {
		return
	}
	f.loaded = catalog
	f.cancelScan()
	f.cancelScan = nil
	f.scanning = nil
	f.sendScan = nil
	f.recent = nil
	if f.rescan {
		f.rescan = false
		f.startScan(catalog.roots)
	}
	if c.files == nil || c.files.dismissed || c.files.query.prefix != "" {
		return
	}
	p := *c.files
	p.catalog = catalog
	c.files = &p
	f.rank(&p)
}

func (f *fileCompletions) apply(p *filePicker, r fileResult) bool {
	if p == nil || p != r.picker || p.dismissed {
		return false
	}
	var selected string
	missing := p.selected < 0
	if !missing && p.selected < len(p.matches) {
		selected = p.matches[p.selected].path
	}
	p.matches, p.status, p.selected = r.matches, r.status, 0
	if missing || selected != "" {
		p.selected = -1
		for i, m := range p.matches {
			if m.path == selected {
				p.selected = i
				break
			}
		}
	}
	if p.catalog != nil && len(p.matches) > 0 {
		if len(f.recent) == 8 {
			f.recent = slices.Delete(f.recent, 0, 1)
		}
		f.recent = append(f.recent, cachedFileQuery{p.query.name, p.matches})
	}
	return true
}

func (f *fileCompletions) handleKey(c *composer, k key, w *workspace.Workspace) bool {
	handled, refresh := c.fileKey(k)
	if refresh {
		if c.files != nil {
			f.retry(c)
		} else {
			f.update(c, w)
		}
	}
	return handled
}
