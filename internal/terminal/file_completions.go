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

func (f *fileCompletions) endMention() {
	if f.cancelScan != nil {
		f.cancelScan()
		f.cancelScan = nil
	}
	f.scanning = nil
	f.sendScan = nil
	f.stopJob()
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
		f.endMention()
		return
	}
	previous := c.files
	if previous != nil && previous.dismissed && previous.query.start == q.start {
		return
	}
	p := &filePicker{query: q}
	c.files = p
	if q.prefix != "" {
		f.endMention()
		f.rank(p)
		return
	}

	sameRoots := func(index *fileCatalog) bool {
		return index != nil && index.roots[0] == q.parent && slices.Equal(index.roots[1:], w.AdditionalDirectories)
	}
	if previous == nil || previous.query.prefix != "" || previous.query.start != q.start || !sameRoots(f.scanning) {
		f.endMention()
		if !sameRoots(f.loaded) {
			f.loaded = nil
			f.recent = nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		f.cancelScan = cancel
		f.scanning = &fileCatalog{ctx: ctx, roots: append([]string{q.parent}, w.AdditionalDirectories...)}
		f.sendScan = f.scans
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

// Keep the visible rows while the new catalog ranks the current query. Giving
// the replacement its own picker identity also discards late search replies.
func (f *fileCompletions) adopt(c *composer, catalog *fileCatalog) {
	if f.scanning != catalog || c.files == nil || c.files.dismissed || c.files.query.prefix != "" {
		return
	}
	f.loaded = catalog
	p := *c.files
	p.catalog = catalog
	c.files = &p
	f.recent = nil
	f.rank(&p)
}

func (f *fileCompletions) apply(p *filePicker, r fileResult) bool {
	if p == nil || p != r.picker || p.dismissed {
		return false
	}
	var selected string
	if p.selected < len(p.matches) {
		selected = p.matches[p.selected].path
	}
	p.matches, p.status, p.selected = r.matches, r.status, 0
	for i, m := range p.matches {
		if m.path == selected {
			p.selected = i
			break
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
