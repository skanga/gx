package mcp

import "context"

// An HTTP startup probe owns its connection until the foreground runtime
// takes it. Typing a prompt during discovery can reuse the same exchange.
type httpStartup struct {
	definition Server
	catalog    Server
	connection *connection
	err        error
	cancel     context.CancelFunc
	done       chan struct{}
}

func (r *Runtime) StartHTTP(ctx context.Context, storage, cwd string, changed chan<- struct{}) {
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		return
	}
	if r.starting == nil {
		r.starting = make(map[string]*httpStartup)
	}
	for _, s := range r.servers {
		if s.Transport != "http" || s.Status != "not_started" || r.connections[s.Name] != nil || r.starting[s.Name] != nil || r.challenges[s.Name].err != nil {
			continue
		}
		start, stop := context.WithCancel(ctx)
		job := &httpStartup{definition: s, catalog: s, cancel: stop, done: make(chan struct{})}
		r.starting[s.Name] = job
		forms := r.Confirm != nil
		go func() {
			defer stop()
			job.connection, job.err = startServer(start, storage, cwd, &job.catalog, forms)
			close(job.done)
			select {
			case changed <- struct{}{}:
			default:
			}
		}()
	}
	r.publishCompletions("")
}

func (r *Runtime) CollectHTTP() {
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
