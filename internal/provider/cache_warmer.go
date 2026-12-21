package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"gx/internal/gateway"
	"gx/internal/model"
	"gx/internal/promptcache"
)

// Keep the request bytes intact except for its top-level reply budget. Changing
// how an embedded value is encoded can make a different cache entry.
func warmPingBody(body []byte) []byte {
	if !json.Valid(body) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(body))
	first, _ := d.Token()
	if first != json.Delim('{') {
		return nil
	}
	start, end := -1, -1
	members := false
	for d.More() {
		k, _ := d.Token()
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return nil
		}
		members = true
		if k != "maxOutputTokens" {
			continue
		}
		if start >= 0 || len(raw) == 0 || !(raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') {
			return nil
		}
		end = int(d.InputOffset())
		start = end - len(raw)
	}
	var replacement string
	if start >= 0 {
		replacement = "1"
	} else {
		_, _ = d.Token()
		start = int(d.InputOffset()) - 1
		end = start
		replacement = `"maxOutputTokens":1`
		if members {
			replacement = "," + replacement
		}
	}
	out := make([]byte, 0, len(body)+len(replacement))
	out = append(out, body[:start]...)
	out = append(out, replacement...)
	return append(out, body[end:]...)
}

type gatewayPingAuthKey struct{}
type gatewayPingSnapshot struct {
	auth    gateway.RequestAuth
	started time.Time
}

func (c *Client) gatewayCachePing(req *http.Request, body []byte, name string) promptcache.Ping {
	body = warmPingBody(body)
	if body == nil {
		return nil
	}
	client := c.httpClient()
	url := req.URL.String()
	headers := req.Header.Clone()
	// Keep the identity used on the wire even if a login rotates during the turn.
	snapshot, _ := req.Context().Value(gatewayPingAuthKey{}).(gatewayPingSnapshot)
	auth := snapshot.auth
	return func(ctx context.Context, latest time.Time) (time.Time, *model.Usage, error) {
		for attempt := 0; ; attempt++ {
			at := time.Now()
			if err := ctx.Err(); err != nil {
				return at, nil, err
			}
			if at.After(latest) {
				if attempt != 0 {
					promptcache.Trace(ctx, "event=resend_skipped reason=late")
				}
				return at, nil, context.DeadlineExceeded
			}
			r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
			if err != nil {
				return at, nil, err
			}
			if attempt != 0 {
				promptcache.Trace(ctx, "event=resend")
			}
			r.Header = headers.Clone()
			resp, err := client.Do(r)
			if err != nil {
				return at, nil, err
			}
			if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
				resp.Body.Close()
				if ctx.Err() != nil {
					promptcache.Trace(ctx, "event=resend_skipped reason=stale")
					return at, nil, ctx.Err()
				}
				if time.Now().After(latest) {
					promptcache.Trace(ctx, "event=resend_skipped reason=late")
					return at, nil, context.DeadlineExceeded
				}
				if auth.Source != "Vercel login" {
					promptcache.Trace(ctx, "event=credential_not_renewed reason=not_shared")
					return at, nil, errors.New("cache ping credential rejected")
				}
				next, ok := auth.StoredReplacement()
				if !ok {
					promptcache.Trace(ctx, "event=credential_not_renewed reason=no_stored_replacement")
					return at, nil, errors.New("cache ping credential rejected")
				}
				promptcache.Trace(ctx, "event=credential_renewed from=store")
				headers.Set("Authorization", "Bearer "+next.Key)
				auth = next
				continue
			}
			if resp.StatusCode/100 != 2 {
				resp.Body.Close()
				return at, nil, errors.New("cache ping rejected")
			}
			// Pings never dispatch tools or expose their answer to the conversation.
			reply, err := readGatewaySearchReply(ctx, io.LimitReader(resp.Body, 8<<20), nil, name, "", strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			resp.Body.Close()
			if errors.Is(err, model.ErrOutputLimit) {
				err = nil
			}
			return at, reply.Usage, err
		}
	}
}
