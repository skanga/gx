package provider

import (
	"context"
	"crypto/sha256"
	"net/http/httptrace"
	"time"

	"gx/internal/debugtrace"
)

// EditorCatalog belongs to one ACP connection. Only the dispatch loop starts
// loads. Cancelling a single request leaves the load available for a retry.
type EditorCatalog struct {
	key     EditorCatalogKey
	done    chan struct{}
	started time.Time
	rows    []CatalogModel
	caps    *capabilityCatalog
	err     error
}

// EditorCatalogKey identifies the endpoint and access used for one model list.
type EditorCatalogKey struct {
	endpoint        string
	credential, key [32]byte
}

func (c *Client) EditorCatalogKey() EditorCatalogKey {
	credential := c.catalogCredential()
	if c.Protocol == "codex" {
		credential = c.UsageIdentity()
	}
	return EditorCatalogKey{c.ConnectionID(), credential, sha256.Sum256([]byte(c.APIKey))}
}

// Start takes ownership of a dedicated client until the connection closes.
func (e *EditorCatalog) Start(ctx context.Context, c *Client) {
	if e == nil || c.Connection != nil || c.Protocol == "chat" {
		return
	}
	key := c.EditorCatalogKey()
	if e.done != nil {
		select {
		case <-e.done:
			if e.key == key && e.err == nil && time.Since(e.started) < time.Minute {
				return
			}
		default:
			return
		}
	}
	e.key, e.started, e.done = key, time.Now(), make(chan struct{})
	go func() {
		defer close(e.done)
		e.rows, e.err = c.loadEditorModels(ctx, 2*time.Second)
		e.caps = c.currentCatalog()
	}()
}

func (e *EditorCatalog) Wait() {
	if e != nil && e.done != nil {
		<-e.done
	}
}

func (e *EditorCatalog) Models(ctx context.Context, c *Client) ([]CatalogModel, error) {
	if e == nil {
		return c.Models(ctx)
	}
	if e.done == nil || c.Connection != nil || time.Since(e.started) >= time.Minute || e.key != c.EditorCatalogKey() {
		return c.loadEditorModels(ctx, 2*time.Second)
	}
	select {
	case <-e.done:
	default:
		trace := debugtrace.OpenContext(ctx, "")
		trace.Line("gateway", "model catalog first load wait started")
		trace.Close()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-e.done:
	}
	if e.key != c.EditorCatalogKey() {
		return c.loadEditorModels(ctx, 2*time.Second)
	}
	if e.err == nil {
		c.capabilityCatalog.Store(e.caps)
	}
	return e.rows, e.err
}

// Only the connection phase has a short deadline. Once connected, the
// provider's normal deadline bounds the rest of the catalog response.
func (c *Client) loadEditorModels(ctx context.Context, connect time.Duration) ([]CatalogModel, error) {
	if c.Connection != nil || c.Protocol == "chat" {
		bounded, cancel := context.WithTimeout(ctx, connect)
		defer cancel()
		return c.Models(bounded)
	}
	wait, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(connect, func() { cancel(context.DeadlineExceeded) })
	defer timer.Stop()
	wait = httptrace.WithClientTrace(wait, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { timer.Stop() }})
	rows, err := c.Models(wait)
	if context.Cause(wait) == context.DeadlineExceeded {
		return nil, context.DeadlineExceeded
	}
	return rows, err
}
