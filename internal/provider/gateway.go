package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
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
		parts := make([]any, 0)
		if m.Role == "assistant" && m.Gateway != nil {
			for _, part := range m.Gateway.Parts {
				parts = append(parts, part)
			}
		} else if m.Content != "" {
			parts = append(parts, object{"type": "text", "text": m.Content})
		}
		for _, file := range gatewayFiles(m.Images) {
			parts = append(parts, file)
		}
		for _, call := range m.Calls {
			names[call.ID] = call.Name
			parts = append(parts, object{"type": "tool-call", "toolCallId": call.ID, "toolName": call.Name, "input": json.RawMessage(call.Arguments)})
		}
		prompt = append(prompt, object{"role": m.Role, "content": parts})
	}
	defs := make([]object, 0, len(tools))
	for _, t := range tools {
		if t.GatewayID != "" {
			defs = append(defs, object{"type": "provider", "id": t.GatewayID, "name": t.Name, "args": t.Parameters})
			index := 0
			if len(prompt) > 0 && prompt[0]["role"] == "system" {
				index = 1
			}
			prompt = slices.Insert(prompt, index, object{"role": "system", "content": searchGuidance})
			continue
		}
		defs = append(defs, object{"type": "function", "name": t.Name, "description": t.Description, "inputSchema": t.Parameters})
	}
	return object{"prompt": prompt, "tools": defs, "toolChoice": object{"type": "auto"}}
}

func readGatewayReply(body io.Reader, emit func(string), name string) (model.Message, error) {
	return readGatewaySearchReply(context.Background(), body, emit, name, "")
}
func readGatewaySearchReply(ctx context.Context, body io.Reader, emit func(string), name, search string) (model.Message, error) {
	report := model.HostedToolEventFrom(ctx)
	progress := streamProgress{firstOutput: traceOutput(body), report: model.StreamProgressFrom(ctx)}
	preview := model.ToolPreviewFrom(ctx)
	var activePreview string
	clearPreview := func() {
		if activePreview != "" {
			preview("", "")
			activePreview = ""
		}
	}
	defer clearPreview()
	var replay []json.RawMessage
	addPart := func(p object) {
		raw, _ := json.Marshal(p)
		replay = append(replay, raw)
	}
	var segment, reasoning strings.Builder
	flushText := func() {
		if segment.Len() > 0 {
			addPart(object{"type": "text", "text": segment.String()})
			segment.Reset()
		}
	}
	pendingHosted := map[string]model.Call{}
	defer func() {
		if report != nil {
			for _, call := range pendingHosted {
				if call.HostedName != "" {
					report(call, "error")
				}
			}
		}
	}()
	seen := map[string]int{}
	var duplicateID bool
	hasHosted := false
	var zero model.Message
	reader := newEventReader(body)
	var text strings.Builder
	var generation, served string
	var calls []model.Call
	type pending struct {
		name      string
		args      strings.Builder
		ended     bool
		invalid   bool
		previewed bool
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
			Type, ID, Delta, ToolName, ModelID string
			ToolCallID, Preliminary            json.RawMessage
			ProviderMetadata                   json.RawMessage
			ProviderExecuted                   json.RawMessage
			Input, Result                      json.RawMessage
			FinishReason                       struct{ Unified, Raw string }
			Usage                              struct {
				InputTokens  struct{ Total, CacheRead, CacheWrite *int64 }
				OutputTokens struct{ Total, Reasoning *int64 }
			}
		}
		if err := decodeStreamEvent(data, &event); err != nil {
			return zero, err
		}
		switch event.Type {
		case "response-metadata":
			generation, served = event.ID, event.ModelID
		case "reasoning-start":
			flushText()
			reasoning.Reset()
		case "reasoning-delta":
			progress.add(&progress.reasoning, event.Delta)
			reasoning.WriteString(event.Delta)
		case "reasoning-end":
			part := object{"type": "reasoning", "text": reasoning.String()}
			if len(event.ProviderMetadata) > 0 {
				part["providerOptions"] = event.ProviderMetadata
			}
			addPart(part)
			reasoning.Reset()
		case "text-end":
			flushText()
		case "text-delta":
			segment.WriteString(event.Delta)
			text.WriteString(event.Delta)
			if emit != nil && event.Delta != "" {
				emit(event.Delta)
			}
		case "tool-input-start":
			progress.started()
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
					before := input.args.Len()
					input.args.WriteString(event.Delta)
					progress.add(&progress.arguments, event.Delta)
					const previewLimit = 16 << 10
					if preview != nil && !input.previewed && !input.invalid && before < previewLimit && strings.Contains(event.Delta, `"`) {
						raw := input.args.String()
						input.previewed = preview(input.name, raw[:min(len(raw), previewLimit)])
						if input.previewed {
							activePreview = event.ID
						}
					}
				}
			}
		case "tool-input-end":
			if input := inputs[event.ID]; input != nil {
				input.ended = true
			}
		case "tool-call":
			progress.started()
			var id string
			_ = json.Unmarshal(event.ToolCallID, &id)
			if id == activePreview {
				clearPreview()
			}
			raw := string(event.Input)
			if strings.HasPrefix(raw, "\"") {
				if json.Unmarshal(event.Input, &raw) != nil {
					return zero, errInvalid
				}
			}
			if input := inputs[id]; input != nil {
				if event.ToolName == "" {
					event.ToolName = input.name
				}
				if len(event.Input) == 0 && input.ended && !input.invalid && input.name == event.ToolName {
					raw = input.args.String()
				}
				delete(inputs, id)
			}
			expectedSearch := search != "" && event.ToolName == search
			hosted := expectedSearch
			switch string(event.ProviderExecuted) {
			case "":
			case "true":
				hosted = true
			case "false":
				hosted = false
			default:
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			if strings.Trim(id, " \t\r\n") == "" {
				if hosted {
					return zero, errors.New("MalformedProviderResultIdentity")
				}
				return zero, errors.New("MalformedAuthoritativeToolIdentity")
			}
			if len(id) > maxToolIDBytes || event.ToolName == "" || len(event.ToolName) > maxToolIDBytes {
				return zero, errors.New("MalformedAuthoritativeToolIdentity")
			}
			seen[id]++
			if seen[id] > 1 {
				duplicateID = true
			}
			if hosted {
				call := functionCall(id, event.ToolName, raw, 256)
				if call.ArgumentError != "" {
					return zero, errors.New("MalformedProviderToolArguments")
				}
				flushText()
				addPart(object{"type": "tool-call", "toolCallId": id, "toolName": call.Name, "input": json.RawMessage(call.Arguments), "providerExecuted": true})
				display := call
				if expectedSearch {
					display.Name, display.HostedName = "web_search", call.Name
					if report != nil {
						report(display, "started")
					}
				}
				pendingHosted[id] = display
				hasHosted = true
				continue
			}
			calls = append(calls, functionCall(id, event.ToolName, raw, 256))
		case "tool-result":
			var id string
			_ = json.Unmarshal(event.ToolCallID, &id)
			call, ok := pendingHosted[id]
			if !ok || seen[id] != 1 || len(event.Result) == 0 || string(event.Result) == "null" {
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			name := cmp.Or(call.HostedName, call.Name)
			if event.ToolName != "" && event.ToolName != name {
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			switch string(event.Preliminary) {
			case "true":
				continue
			case "", "false":
			default:
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			flushText()
			addPart(object{"type": "tool-result", "toolCallId": id, "toolName": name, "output": object{"type": "json", "value": event.Result}})
			delete(pendingHosted, id)
			if report != nil && call.HostedName != "" {
				report(call, "completed")
			}
		case "error":
			failure.observe(gatewayErrorEvent(data))
		case "finish":
			if b, ok := body.(*tracedBody); ok {
				b.trace.call.ProviderStopReason = safeCallText(event.FinishReason.Raw, 48)
			}
			if err := failure.finish(data, event.FinishReason.Unified); err != nil {
				return zero, err
			}
			if duplicateID {
				return zero, errors.New("MalformedAuthoritativeToolIdentity")
			}
			if len(pendingHosted) > 0 {
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			msg := assistantReply(text.String(), generation, name, served)
			if hasHosted {
				flushText()
				msg.Gateway = &model.GatewayReplay{Parts: replay, Continue: event.FinishReason.Unified == "tool-calls"}
			}
			msg.ServedBy = gatewayServedBy(event.ProviderMetadata)
			var tier struct{ Gateway struct{ ServiceTier string } }
			if json.Unmarshal(event.ProviderMetadata, &tier) == nil {
				msg.UltrafastServed = tier.Gateway.ServiceTier == "ultrafast"
			}
			in, out := event.Usage.InputTokens, event.Usage.OutputTokens
			for _, count := range []*int64{in.Total, in.CacheRead, in.CacheWrite, out.Total, out.Reasoning} {
				if count != nil && *count < 0 {
					return zero, errInvalid
				}
			}
			if in.Total != nil || out.Total != nil || in.CacheRead != nil || in.CacheWrite != nil || out.Reasoning != nil {
				msg.Usage = &model.Usage{Input: in.Total, Output: out.Total, CacheRead: in.CacheRead, CacheWrite: in.CacheWrite, Reasoning: out.Reasoning}
			}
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
	detail = safeCallText(model.RedactDiagnostic(detail), 768)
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
