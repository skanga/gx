package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"gx/internal/model"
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
			return nil, missingConnectionEnv(fmt.Sprintf("provider %s needs environment variable %s", c.Protocol, send.Env))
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
			return rows, err
		}
		for _, model := range remote {
			add(model.ID, c.Connection.Defaults)
		}
	}
	return rows, nil
}

const ConfiguredModelsExplanation = "Models from settings and, with fetch_models, the server; explicit model IDs need no catalog."

type missingConnectionEnv string

func (e missingConnectionEnv) Error() string { return string(e) }

var errMalformedModelCatalog = errors.New("invalid provider model catalog")

// ListConfiguredModels keeps declared models available when optional discovery fails.
func (c *Client) ListConfiguredModels(ctx context.Context) ([]CatalogModel, string, error) {
	return c.loadConnectionModels(ctx, true)
}

func (c *Client) loadConnectionModels(parent context.Context, browse bool) ([]CatalogModel, string, error) {
	ctx, cancel := context.WithTimeout(parent, timeoutDuration(c.Connection.Timeouts.FirstResponseMS, 30*time.Second))
	defer cancel()
	rows, err := c.connectionModels(ctx)
	if parent.Err() != nil {
		return nil, "", parent.Err()
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		return rows, "", nil
	}
	if !browse && (len(rows) == 0 || ctx.Err() != nil) {
		return nil, "", err
	}
	var missing missingConnectionEnv
	var status interface{ HTTPStatus() int }
	reason := "the server could not be reached"
	switch {
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded:
		reason = "the server did not answer in time"
	case errors.As(err, &missing):
		reason = "its key or a header is not set in the environment"
	case errors.As(err, &status):
		reason = "the server refused the request"
	case errors.Is(err, errMalformedModelCatalog):
		reason = "the reply was not a model list"
	}
	return rows, fmt.Sprintf("could not get the model list of %s: %s; showing the models in settings", c.Protocol, reason), nil
}

func configuredCatalogRows(body []byte) ([]CatalogModel, error) {
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '{' {
		var envelope struct{ Data json.RawMessage }
		if json.Unmarshal(body, &envelope) != nil {
			return nil, errMalformedModelCatalog
		}
		body = envelope.Data
	}
	var entries []json.RawMessage
	if json.Unmarshal(body, &entries) != nil || entries == nil {
		return nil, errMalformedModelCatalog
	}
	var rows []CatalogModel
	for _, raw := range entries {
		var m struct{ ID string }
		if json.Unmarshal(raw, &m) == nil && model.ValidModelID(m.ID) {
			rows = append(rows, CatalogModel{ID: m.ID})
		}
	}
	return rows, nil
}
