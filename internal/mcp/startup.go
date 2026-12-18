package mcp

import (
	"context"
	"crypto/sha256"
	"gx/internal/profile"
	"time"
)

// A startup probe owns its connection until the foreground runtime
// takes it. Typing a prompt during discovery can reuse the same exchange.
type serverStartup struct {
	definition Server
	catalog    Server
	connection *connection
	err        error
	cancel     context.CancelFunc
	done       chan struct{}
}

// fx retries discovery after 1, 2, 4, 8, 16, 30 and 30 seconds.
type startupRetry struct {
	failure   error
	key       inventoryKey
	grantHash [sha256.Size]byte
	attempts  int
	next      time.Time
}

func (retry startupRetry) due() bool { return !retry.next.IsZero() && !time.Now().Before(retry.next) }

func (retry startupRetry) status() string {
	if retry.next.IsZero() {
		return "failed"
	}
	return "retrying"
}

func (r *Runtime) recordStartupRetry(s *Server, failure error, hash [sha256.Size]byte) {
	if r.startupRetries == nil {
		r.startupRetries = make(map[string]startupRetry)
	}
	retry := r.startupRetries[s.Name]
	retry.key = inventoryKey{s.identity, s.Source, s.File, s.Status}
	if retry.grantHash != hash {
		retry.attempts = 0
	}
	retry.failure = failure
	retry.grantHash = hash
	retry.attempts++
	retry.next = time.Time{}
	if retry.attempts < 8 {
		retry.next = time.Now().Add(min(30*time.Second, time.Second<<(retry.attempts-1)))
	}
	r.startupRetries[s.Name] = retry
}

// NextStartupRetry is read by the idle terminal between foreground operations.
func (r *Runtime) NextStartupRetry() time.Time {
	var next time.Time
	for name, retry := range r.startupRetries {
		if !retry.next.IsZero() && r.starting[name] == nil && (next.IsZero() || retry.next.Before(next)) {
			next = retry.next
		}
	}
	return next
}

func (r *Runtime) StartConfigured(ctx context.Context, storage, cwd string, changed chan<- struct{}) {
	r.startConfigured(ctx, storage, cwd, changed, false)
}

// PendingApprovals lists only the project servers visible to this agent.
func (r *Runtime) PendingApprovals() []string {
	var names []string
	for _, s := range r.servers {
		if s.Source == "project" && s.Status == "waiting_for_approval" {
			names = append(names, s.Name)
		}
	}
	return names
}

// ProjectTrustPending reports whether this workspace can use the folder-wide grant.
func (r *Runtime) ProjectTrustPending() bool {
	for _, s := range r.servers {
		if s.Source == "project" && s.Status == "waiting_for_approval" {
			return !profile.FolderTrustRefused(r.storage, r.cwd)
		}
	}
	return false
}

func (r *Runtime) RetryStartup(ctx context.Context, changed chan<- struct{}) {
	r.startConfigured(ctx, r.storage, r.cwd, changed, true)
}

func (r *Runtime) startConfigured(ctx context.Context, storage, cwd string, changed chan<- struct{}, retriesOnly bool) {
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		return
	}
	if r.starting == nil {
		r.starting = make(map[string]*serverStartup)
	}
	for _, s := range r.servers {
		retry, retrying := r.startupRetries[s.Name]
		if retriesOnly && !retrying || retrying && !retry.due() {
			continue
		}
		if retrying {
			r.dropServer(s.Name)
		}
		// Only retry stdio servers that were previously started. Refresh
		// above drops the retry if approval or the definition has changed.
		eligible := s.Transport == "http" || s.Transport == "stdio" && (s.folderTrusted || retrying)
		if !eligible || s.Status != "not_started" || r.connections[s.Name] != nil || r.starting[s.Name] != nil || r.challenges[s.Name].err != nil {
			continue
		}
		start, stop := context.WithCancel(ctx)
		job := &serverStartup{definition: s, catalog: s, cancel: stop, done: make(chan struct{})}
		r.starting[s.Name] = job
		forms, modes := r.Confirm != nil, r.EditorInput
		go func() {
			defer stop()
			job.connection, job.err = startServer(start, storage, cwd, &job.catalog, forms, modes)
			close(job.done)
			select {
			case changed <- struct{}{}:
			default:
			}
		}()
	}
	r.publishCompletions("")
}

func (r *Runtime) CollectStartup() {
	for name, job := range r.starting {
		select {
		case <-job.done:
			if s := r.server(name); s != nil {
				_ = r.load(s)
			}
			if r.starting[name] != nil {
				r.discardStartup(name)
			}
		default:
		}
	}
}

func (r *Runtime) discardStartup(name string) {
	job := r.starting[name]
	delete(r.starting, name)
	job.cancel()
	<-job.done
	if job.connection != nil {
		job.connection.close()
	}
}
