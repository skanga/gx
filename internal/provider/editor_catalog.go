package provider

import (
	"context"
	"crypto/sha256"
	"time"
)

// EditorCatalog belongs to one ACP connection. Only the dispatch loop starts
// loads. Cancelling a single request leaves the load available for a retry.
type EditorCatalog struct {
	key     editorCatalogKey
	done    chan struct{}
	started time.Time
	rows    []CatalogModel
	caps    *capabilityCatalog
	err     error
}

type editorCatalogKey struct {
	endpoint        string
	credential, key [32]byte
}

func editorKey(c *Client) editorCatalogKey {
	credential := c.catalogCredential()
	if c.Protocol == "codex" {
		credential = c.UsageIdentity()
	}
	return editorCatalogKey{c.ConnectionID(), credential, sha256.Sum256([]byte(c.APIKey))}
}

// Start takes ownership of a dedicated client until the connection closes.
func (e *EditorCatalog) Start(ctx context.Context, c *Client) {
	if e == nil || c.Connection != nil || c.Protocol == "chat" {
		return
	}
	key := editorKey(c)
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
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		e.rows, e.err = c.Models(bounded)
		e.caps = c.currentCatalog()
	}()
}

func (e *EditorCatalog) Wait() {
	if e != nil && e.done != nil {
		<-e.done
	}
}

func (e *EditorCatalog) Models(ctx context.Context, c *Client) ([]CatalogModel, error) {
	if e == nil || e.done == nil || c.Connection != nil || time.Since(e.started) >= time.Minute || e.key != editorKey(c) {
		return c.Models(ctx)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-e.done:
	}
	if e.key != editorKey(c) || e.err != nil && time.Since(e.started) > 2*time.Second {
		return c.Models(ctx)
	}
	if e.err == nil {
		c.capabilityCatalog.Store(e.caps)
	}
	return e.rows, e.err
}
