// Package provider translates the two streaming APIs into complete assistant turns.
package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"net"
	"net/http"
	"strings"

	"gx/internal/model"
)

type Client struct {
	Protocol, BaseURL, Model, APIKey, AuthPath string
	HTTP                                       *http.Client
	listen                                     func(string, string) (net.Listener, error) // Overridden by in-memory callback tests.
	issuer                                     string                                     // Overridden by local OAuth tests.
}

func (c *Client) httpClient() *http.Client {
	client := http.Client{}
	if c.HTTP != nil {
		client = *c.HTTP
	}
	// Never forward credentials or history through a redirect.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

type object = map[string]any

func requestBody(codex bool, name, endpointHash string, history []model.Message, tools []model.Tool) object {
	result := object{"model": name, "stream": true}
	schemas := make([]object, 0, len(tools))
	for _, t := range tools {
		def := object{"name": t.Name, "description": t.Description, "parameters": t.Parameters}
		if codex {
			def["type"] = "function"
		} else {
			def = object{"type": "function", "function": def}
		}
		schemas = append(schemas, def)
	}
	if len(schemas) > 0 {
		result["tools"] = schemas
	}
	items := make([]object, 0, len(history))
	var instructions []string
	for _, m := range history {
		if codex {
			switch m.Role {
			case "system", "developer":
				if m.Content != "" {
					instructions = append(instructions, m.Content)
				}
			case "tool":
				items = append(items, object{"type": "function_call_output", "call_id": m.ToolCallID, "output": m.Content})
			case "user":
				items = append(items, object{"role": "user", "content": []object{{"type": "input_text", "text": m.Content}}})
			case "assistant":
				if replay := m.Codex; replay != nil && replay.Model == name && replay.EndpointHash == endpointHash {
					for _, r := range replay.Items {
						item := object{"type": "reasoning", "encrypted_content": r.Encrypted, "summary": r.Summary}
						if r.ID != "" {
							item["id"] = r.ID
						}
						items = append(items, item)
					}
				}
				if m.Content != "" {
					items = append(items, object{"type": "message", "role": "assistant", "status": "completed", "content": []object{{"type": "output_text", "text": m.Content, "annotations": []string{}}}})
				}
				for _, call := range m.Calls {
					items = append(items, object{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": call.Arguments})
				}
			}
		} else {
			item := object{"role": m.Role, "content": m.Content}
			if m.Role == "tool" {
				item["tool_call_id"] = m.ToolCallID
			}
			if len(m.Calls) > 0 {
				calls := make([]object, 0, len(m.Calls))
				for _, call := range m.Calls {
					calls = append(calls, object{"type": "function", "id": call.ID, "function": object{"name": call.Name, "arguments": call.Arguments}})
				}
				item["tool_calls"] = calls
			}
			items = append(items, item)
		}
	}
	if codex {
		prompt := strings.Join(instructions, "\n\n")
		if prompt == "" {
			prompt = "You are a helpful assistant."
		}
		result["input"] = append([]object{{"role": "developer", "content": []object{{"type": "input_text", "text": prompt}}}}, items...)
		result["store"] = false
		result["include"] = []string{"reasoning.encrypted_content"}
		if len(schemas) > 0 {
			result["tool_choice"] = "auto"
			result["parallel_tool_calls"] = true
		}
		result["text"] = object{"verbosity": "low"}
	} else {
		result["messages"] = items
	}
	return result
}

func (c *Client) Turn(ctx context.Context, history []model.Message, tools []model.Tool, emit func(string)) (model.Message, error) {
	var zero model.Message
	codex := c.Protocol == "codex"
	if !codex && c.Protocol != "" && c.Protocol != "chat" {
		return zero, errors.New("unknown provider protocol")
	}
	if c.Model == "" {
		return zero, errors.New("select a provider model with -model or GX_MODEL")
	}
	base, suffix := strings.TrimRight(c.BaseURL, "/"), "/chat/completions"
	if codex {
		suffix = "/responses"
		if base == "" {
			base = "https://chatgpt.com/backend-api/codex"
		}
	} else if base == "" {
		base = "https://api.openai.com/v1"
	}
	// A configured URL can contain credentials. Persist only its fingerprint.
	endpointHash := fmt.Sprintf("%x", sha256.Sum256([]byte(base)))
	body, err := json.Marshal(requestBody(codex, c.Model, endpointHash, history, tools))
	if err != nil {
		return zero, err
	}
	cred := credentials{AccessToken: c.APIKey}
	subscription := codex && c.APIKey == ""
	if subscription {
		if base != "https://chatgpt.com/backend-api/codex" && c.issuer == "" {
			return zero, errors.New("subscription credentials require the Codex endpoint")
		}
		cred, err = c.access(ctx, "")
		if err != nil {
			return zero, err
		}
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, "POST", base+suffix, bytes.NewReader(body))
		if err != nil {
			return zero, errors.New("invalid provider URL")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		if cred.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
		}
		if codex {
			req.Header.Set("OpenAI-Beta", "responses=experimental")
			req.Header.Set("originator", "gx")
			if cred.AccountID != "" {
				req.Header.Set("ChatGPT-Account-ID", cred.AccountID)
			}
		}
		resp, err := c.httpClient().Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			return zero, errors.New("provider connection failed")
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			if resp.StatusCode == 401 && subscription && attempt == 0 {
				cred, err = c.access(ctx, cred.AccessToken)
				if err != nil {
					return zero, err
				}
				continue
			}
			if resp.StatusCode == 401 {
				if subscription {
					return zero, errors.New("Codex rejected the login; run gx login")
				}
				return zero, errors.New("provider returned HTTP 401; check GX_API_KEY")
			}
			return zero, fmt.Errorf("provider returned HTTP %d", resp.StatusCode)
		}
		msg, err := readStream(resp.Body, codex, emit)
		resp.Body.Close()
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		if msg.Codex != nil {
			msg.Codex.EndpointHash = endpointHash
			msg.Codex.Model = c.Model
		}
		return msg, err
	}
}

// ReviewTurn uses the subscription catalog's dedicated permission reviewer.
func (c *Client) ReviewTurn(ctx context.Context, history []model.Message) (model.Message, error) {
	reviewer := *c
	if reviewer.Protocol == "codex" {
		reviewer.Model = "gpt-5.6-luna"
	}
	return reviewer.Turn(ctx, history, nil, nil)
}
