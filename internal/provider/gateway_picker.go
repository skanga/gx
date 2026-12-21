package provider

import (
	"context"
	"crypto/sha256"
	"slices"
	"time"

	"gx/internal/gateway"
)

type gatewayPickerCatalog struct {
	origin     string
	credential [sha256.Size]byte
	catalog    gateway.Catalog
	retryAt    time.Time
	backoff    time.Duration
	notice     string
	failure    error
}

func (c *Client) PickerRetry() (time.Time, string) {
	cached := c.gatewayPickerCatalog.Load()
	if cached != nil && !cached.retryAt.IsZero() && cached.credential == c.catalogCredential() {
		if origin, err := gateway.Origin(); err == nil && origin == cached.origin {
			return cached.retryAt, cached.notice
		}
	}
	return time.Time{}, ""
}

func (c *Client) browseGatewayCatalog(ctx context.Context, credential [sha256.Size]byte) (gateway.Catalog, string, error) {
	if err := ctx.Err(); err != nil {
		return gateway.Catalog{}, "", err
	}
	origin, err := gateway.Origin()
	if err != nil {
		return gateway.Catalog{}, "", err
	}
	prior := c.gatewayPickerCatalog.Load()
	sameAccess := prior != nil && prior.origin == origin && prior.credential == credential
	if sameAccess && time.Now().Before(prior.retryAt) {
		return prior.catalog, prior.notice, prior.failure
	}
	cat, err := gateway.FetchCatalog(ctx)
	if ctx.Err() != nil {
		return gateway.Catalog{}, "", ctx.Err()
	}
	if sameAccess && cat.PublicNotice != "" && prior.catalog.PublicNotice == "" {
		// An anonymous fallback must never restore a private snapshot, even on a later retry.
		c.gatewayPickerCatalog.CompareAndSwap(prior, nil)
		prior, sameAccess = nil, false
	}
	next := &gatewayPickerCatalog{origin: origin, credential: credential, catalog: cat}
	next.notice = gateway.CatalogRetryNotice(err)
	if err != nil && next.notice == "" {
		// A permanent error stops any retry left over from a transient failure.
		if sameAccess && !prior.retryAt.IsZero() {
			c.gatewayPickerCatalog.CompareAndSwap(prior, nil)
		}
		return gateway.Catalog{}, "", err
	}
	if sameAccess && len(cat.Entries) == 0 {
		next.catalog = prior.catalog
	}
	if err != nil {
		next.backoff = 5 * time.Second
		if sameAccess {
			next.backoff = min(5*time.Minute, max(next.backoff, prior.backoff*2))
		}
		next.retryAt = time.Now().Add(next.backoff)
		if len(next.catalog.Entries) == 0 {
			next.failure = err
		}
	}
	if credential == c.catalogCredential() {
		c.gatewayPickerCatalog.CompareAndSwap(prior, next)
	}
	return next.catalog, next.notice, next.failure
}

func (c *Client) gatewayModels(ctx context.Context, browse bool, credential [sha256.Size]byte) ([]CatalogModel, string, error) {
	var cat gateway.Catalog
	var notice string
	var err error
	if c.HostCredentials {
		cat, err = gateway.FetchSDKCatalog(ctx, c.httpClient(), c.APIKey)
	} else if browse {
		cat, notice, err = c.browseGatewayCatalog(ctx, credential)
	} else {
		cat, err = gateway.FetchPrivateCatalog(ctx)
	}
	if err != nil {
		return nil, "", err
	}
	if notice == "" {
		notice = cat.PickerNotice()
	}
	rows := make([]CatalogModel, 0, len(cat.Entries))
	denied := cat.PublicNotice != "" || c.teamHasNoPass()
	for _, m := range cat.PickerEntries() {
		rows = append(rows, CatalogModel{ID: m.ID, Source: "gateway", FastVariantOf: m.FastVariantOf, Capabilities: &Capabilities{TokenPass: m.TokenPass && !denied, ImageInput: &m.Vision, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxTokens, Efforts: slices.Clone(m.Efforts), Fast: m.Fast, Ultrafast: m.Ultrafast}})
	}
	return rows, notice, nil
}
