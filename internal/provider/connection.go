package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"gx/internal/profile"
)

func (c *Client) connectionHeaders(req *http.Request) (*helperCredential, error) {
	var lease *helperCredential
	if len(c.Connection.Command) > 0 {
		cred, err := c.helperCredential(req.Context())
		if err != nil {
			return nil, err
		}
		lease = cred
		req.Header.Set("Authorization", "Bearer "+cred.Token)
		for k, v := range cred.Headers {
			req.Header.Set(k, v)
		}
	}
	for _, send := range c.Connection.Sends {
		value := os.Getenv(send.Env)
		if value == "" {
			return nil, fmt.Errorf("provider %s needs environment variable %s", c.Protocol, send.Env)
		}
		if send.Header == "Authorization" {
			value = "Bearer " + value
		}
		req.Header.Set(send.Header, value)
	}
	return lease, nil
}

func connectionCapabilities(meta profile.ConnectionModel) Capabilities {
	return Capabilities{ContextWindow: meta.ContextWindow, MaxOutputTokens: meta.MaxOutputTokens, ImageInput: meta.Vision, Efforts: meta.EffortNames()}
}

func (c *Client) connectionModels(ctx context.Context) ([]CatalogModel, error) {
	rows := []CatalogModel{}
	seen := make(map[string]bool)
	add := func(id string, meta profile.ConnectionModel) {
		if seen[id] {
			return
		}
		seen[id] = true
		row := CatalogModel{ID: id, Source: c.Protocol}
		if meta.ContextWindow != 0 || meta.MaxOutputTokens != 0 || meta.Vision != nil || meta.Efforts != nil || meta.ToolUse != nil {
			caps := connectionCapabilities(meta)
			row.Capabilities = &caps
		}
		rows = append(rows, row)
	}
	for _, model := range c.Connection.Models {
		add(model.ID, model)
	}
	if c.Connection.FetchModels {
		remote, err := c.fetchModels(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if len(rows) == 0 {
				return nil, err
			}
			return rows, nil
		}
		for _, model := range remote {
			add(model.ID, c.Connection.Defaults)
		}
	}
	return rows, nil
}
