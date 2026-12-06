package provider

import (
	"cmp"
	"encoding/json"
	"io"
	"regexp"
	"strings"

	"gx/internal/model"
)

func gatewayFiles(images []model.Image) []object {
	parts := make([]object, 0, len(images))
	for _, img := range images {
		parts = append(parts, object{"type": "file", "mediaType": img.MediaType, "data": object{"type": "data", "data": img.Base64}})
	}
	return parts
}

func gatewayBody(history []model.Message, tools []model.Tool) object {
	prompt := make([]object, 0, len(history))
	names := map[string]string{}
	for i := 0; i < len(history); {
		m := history[i]
		i++
		if m.Role == "tool" {
			var parts, files []object
			for {
				kind := "text"
				if m.ToolFailed {
					kind = "error-text"
				}
				output := object{"type": kind, "value": m.Content}
				parts = append(parts, object{"type": "tool-result", "toolCallId": m.ToolCallID, "toolName": names[m.ToolCallID], "output": output})
				files = append(files, gatewayFiles(m.Images)...)
				if i == len(history) || history[i].Role != "tool" {
					break
				}
				m = history[i]
				i++
			}
			prompt = append(prompt, object{"role": "tool", "content": parts})
			if len(files) > 0 {
				prompt = append(prompt, object{"role": "user", "content": files})
			}
			continue
		}
		if m.Role == "system" || m.Role == "developer" {
			prompt = append(prompt, object{"role": "system", "content": m.Content})
			continue
		}
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		parts := make([]object, 0)
		if m.Content != "" {
			parts = append(parts, object{"type": "text", "text": m.Content})
		}
		parts = append(parts, gatewayFiles(m.Images)...)
		for _, call := range m.Calls {
			names[call.ID] = call.Name
			parts = append(parts, object{"type": "tool-call", "toolCallId": call.ID, "toolName": call.Name, "input": json.RawMessage(call.Arguments)})
		}
		prompt = append(prompt, object{"role": m.Role, "content": parts})
	}
	defs := make([]object, 0, len(tools))
	for _, t := range tools {
		defs = append(defs, object{"type": "function", "name": t.Name, "description": t.Description, "inputSchema": t.Parameters})
	}
	return object{"prompt": prompt, "tools": defs, "toolChoice": object{"type": "auto"}}
}

func readGatewayReply(body io.Reader, emit func(string), name string) (model.Message, error) {
	var zero model.Message
	reader := newEventReader(body)
	var text strings.Builder
	var generation, served string
	var calls []model.Call
	type pending struct {
		name    string
		args    strings.Builder
		ended   bool
		invalid bool
	}
	inputs := map[string]*pending{}
	var failure gatewayFailure
	for {
		data, err := reader.next()
		if err == io.EOF || err == nil && data == "[DONE]" {
			if failure.rank > gatewayUncoded {
				return zero, failure.err
			}
			return zero, incompleteStream()
		}
		if err != nil {
			return zero, streamReadFailure(err)
		}
		var event struct {
			Type, ID, Delta, ToolName, ToolCallID, ModelID string
			ProviderMetadata                               json.RawMessage
			ProviderExecuted                               bool
			Input                                          json.RawMessage
			FinishReason                                   struct{ Unified string }
			Usage                                          struct {
				InputTokens  struct{ Total, CacheRead, CacheWrite *int64 }
				OutputTokens struct{ Total *int64 }
			}
		}
		if err := decodeStreamEvent(data, &event); err != nil {
			return zero, err
		}
		switch event.Type {
		case "response-metadata":
			generation, served = event.ID, event.ModelID
		case "text-delta":
			text.WriteString(event.Delta)
			if emit != nil && event.Delta != "" {
				emit(event.Delta)
			}
		case "tool-input-start":
			if event.ID != "" {
				if input := inputs[event.ID]; input == nil {
					inputs[event.ID] = &pending{name: event.ToolName}
				} else if input.name != event.ToolName || input.ended {
					input.invalid = true
				}
			}
		case "tool-input-delta":
			if input := inputs[event.ID]; input != nil {
				if input.ended {
					input.invalid = true
				} else {
					input.args.WriteString(event.Delta)
				}
			}
		case "tool-input-end":
			if input := inputs[event.ID]; input != nil {
				input.ended = true
			}
		case "tool-call":
			if event.ProviderExecuted {
				continue
			}
			raw := string(event.Input)
			if strings.HasPrefix(raw, "\"") {
				if json.Unmarshal(event.Input, &raw) != nil {
					return zero, errInvalid
				}
			}
			if input := inputs[event.ToolCallID]; input != nil {
				if event.ToolName == "" {
					event.ToolName = input.name
				}
				if len(event.Input) == 0 && input.ended && !input.invalid && input.name == event.ToolName {
					raw = input.args.String()
				}
				delete(inputs, event.ToolCallID)
			}
			if event.ToolName == "" {
				return zero, errInvalid
			}
			calls = append(calls, functionCall(event.ToolCallID, event.ToolName, raw, 256))
		case "error":
			failure.observe(gatewayErrorEvent(data))
		case "finish":
			if err := failure.finish(data, event.FinishReason.Unified); err != nil {
				return zero, err
			}
			msg := assistantReply(text.String(), generation, name, served)
			msg.ServedBy = gatewayServedBy(event.ProviderMetadata)
			var tier struct{ Gateway struct{ ServiceTier string } }
			if json.Unmarshal(event.ProviderMetadata, &tier) == nil {
				msg.UltrafastServed = tier.Gateway.ServiceTier == "ultrafast"
			}
			in, out := event.Usage.InputTokens, event.Usage.OutputTokens
			for _, count := range []*int64{in.Total, in.CacheRead, in.CacheWrite, out.Total} {
				if count != nil && *count < 0 {
					return zero, errInvalid
				}
			}
			if in.Total != nil || out.Total != nil || in.CacheRead != nil || in.CacheWrite != nil {
				msg.Usage = &model.Usage{Input: in.Total, Output: out.Total, CacheRead: in.CacheRead, CacheWrite: in.CacheWrite}
			}
			assignReplyCallIDs(calls)
			msg.Calls = calls
			switch event.FinishReason.Unified {
			case "stop", "tool-calls":
				return msg, nil
			case "length":
				msg.OutputCut = &model.OutputCut{Skipped: len(inputs)}
				return msg, model.ErrOutputLimit
			default:
				return zero, errInvalid
			}
		}
	}
}

func gatewayServedBy(data json.RawMessage) string {
	var meta struct {
		Gateway struct{ Routing map[string]json.RawMessage }
	}
	if json.Unmarshal(data, &meta) != nil {
		return ""
	}
	value, ok := meta.Gateway.Routing["finalProvider"]
	if !ok {
		value = meta.Gateway.Routing["resolvedProvider"]
	}
	var name string
	if json.Unmarshal(value, &name) != nil || len(name) > 128 {
		return ""
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x21 || name[i] > 0x7e {
			return ""
		}
	}
	return name
}

var gatewaySecret = regexp.MustCompile(`(?i)(bearer[ \t]+|[a-z0-9_]*(?:api[_-]?key|token|password|secret)["']?\s*[:=]\s*["']?)[^\s,"';}]+`)
var gatewayKey = regexp.MustCompile(`(?:sk-|ghp_|gho_|github_pat_|vcp_)[A-Za-z0-9_-]{12,}`)

// Gateway reports both account denials and scoped key restrictions as HTTP 403.
func gatewayForbidden(raw []byte, credential string) (detail string, noPass bool) {
	var payload struct {
		Error struct {
			Code, Type, Message, Provider string
			Param                         json.RawMessage
		}
	}
	if json.Unmarshal(raw, &payload) != nil {
		return "", false
	}
	e := payload.Error
	var param struct{ Name, Message string }
	_ = json.Unmarshal(e.Param, &param)
	code, msg := cmp.Or(e.Code, e.Type, param.Name), cmp.Or(e.Message, param.Message)
	detail = "API access denied · HTTP 403"
	if e.Provider != "" {
		detail += " · Provider: " + e.Provider
	}
	if code != "" {
		detail += " · " + code
	}
	if msg != "" && msg != code {
		if code != "" {
			detail += ": "
		} else {
			detail += " · "
		}
		detail += msg
	}
	if credential != "" {
		detail = strings.ReplaceAll(detail, credential, "[redacted]")
	}
	detail = gatewaySecret.ReplaceAllString(detail, "${1}[redacted]")
	detail = safeCallText(gatewayKey.ReplaceAllString(detail, "[redacted]"), 768)
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "token pass credits are used up"):
		detail += " · This API key spends only Token Pass credit. Wait for the next billing period or use a standard AI Gateway key."
	case strings.Contains(lower, "scoped to vercel token pass"):
		detail += " · Choose a Token Pass model in /model at standard speed, or use a standard AI Gateway key."
	case strings.Contains(lower, "requires an active vercel token pass"):
		detail += " · Check the team's Token Pass subscription at https://vercel.com/d?to=%2F%5Bteam%5D%2F%7E%2Fai-gateway%2Ftoken-pass or use a credential for a team with an active pass."
		noPass = true
	}
	return detail, noPass
}
