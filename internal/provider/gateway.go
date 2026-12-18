package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gx/internal/debugtrace"
	"gx/internal/jsonwire"
	"gx/internal/model"
)

func gatewayFiles(images []model.Image) []object {
	parts := make([]object, 0, len(images))
	for _, img := range images {
		parts = append(parts, object{"type": "file", "mediaType": img.MediaType, "data": object{"type": "data", "data": img.Base64}})
	}
	return parts
}

func appendGatewaySystem(prompt []object, m model.Message, family string) []object {
	start := 0
	if family != "" && !m.RuntimeNote && m.ContextNote == "" {
		for _, end := range m.CacheBreaks {
			if end <= start || end > len(m.Content) {
				continue
			}
			var marker object
			switch family {
			case "anthropic":
				marker = object{"cacheControl": object{"type": "ephemeral"}}
			case "openai":
				marker = object{"promptCacheBreakpoint": object{"mode": "explicit"}}
			case "bedrock":
				marker = object{"cachePoint": object{"type": "default"}}
			}
			prompt = append(prompt, object{"role": "system", "content": m.Content[start:end], "providerOptions": object{family: marker}})
			start = end
		}
	}
	if start == 0 || strings.TrimSpace(m.Content[start:]) != "" {
		prompt = append(prompt, object{"role": "system", "content": m.Content[start:]})
	}
	return prompt
}

func gatewayBody(name string, history []model.Message, tools []model.Tool, effortLevels []string, cachePrompt bool) object {
	cacheFamily := ""
	if cachePrompt {
		cacheFamily = model.GatewayCacheFamily(name)
	}
	prompt := make([]object, 0, len(history))
	updates := model.GatewayCompactionVendor(name) == "openai" && len(effortLevels) > 0
	calls := map[string]model.Call{}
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
				call := calls[m.ToolCallID]
				parts = append(parts, object{"type": "tool-result", "toolCallId": cmp.Or(call.GatewayRepeatOf, m.ToolCallID), "toolName": call.Name, "output": output})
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
			prompt = appendGatewaySystem(prompt, m, cacheFamily)
			continue
		}
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if updates && m.Role == "user" && m.EffortUpdate != "" && slices.Contains(effortLevels, m.EffortUpdate) {
			prompt = append(prompt, object{"role": "system", "content": "", "providerOptions": object{"openai": object{"reasoningEffortUpdate": m.EffortUpdate}}})
		}
		parts := gatewayMessageParts(name, m)
		for _, file := range gatewayFiles(m.Images) {
			parts = append(parts, file)
		}
		for _, call := range m.Calls {
			calls[call.ID] = call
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
	return readGatewaySearchReply(context.Background(), body, emit, name, "", "")
}

func gatewayGenerationID(raw json.RawMessage) string {
	var metadata map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &metadata) != nil {
		return ""
	}
	var gateway map[string]json.RawMessage
	var id string
	if json.Unmarshal(metadata["gateway"], &gateway) != nil || json.Unmarshal(gateway["generationId"], &id) != nil ||
		len(id) != 30 || !strings.HasPrefix(id, "gen_") {
		return ""
	}
	for _, c := range id[4:] {
		if !strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", c) {
			return ""
		}
	}
	return id
}

// Keep only a display label across attempts. An incomplete toolbox call has
// no visible identity until its operation and (for a carried read) target arrive.
func reportProvisional(report model.ProvisionalTool, id, name, prefix string) bool {
	if id == "" || len(id) > maxToolIDBytes || name == "" || len(name) > maxToolIDBytes {
		return true
	}
	switch name {
	case "web_search", "exa_search", "parallel_search", "perplexity_search":
		return true
	}
	var fields, nested map[string]json.RawMessage
	if prefix != "" {
		container := "arguments"
		if name == "subagent" {
			container = "request"
		}
		fields, nested = model.StreamedToolFields(prefix, container)
	}
	field := func(key string) string {
		var value string
		_ = json.Unmarshal(fields[key], &value)
		return value
	}
	carried := false
	var detail string
	if name == "toolbox" {
		switch run := field("run"); {
		case run != "" && !strings.HasPrefix(run, "mcp_"):
			name, fields, carried = run, nested, true
		case run != "":
			detail = run
		case strings.Trim(field("search"), " \t\r\n") != "":
			detail = field("search")
		case fields["search"] != nil:
			detail = field("server")
		default:
			detail = field("open")
			if resource := field("resource"); resource != "" && resource != "SKILL.md" {
				detail = resource
			}
		}
	}
	switch name {
	case "read_file", "list_files":
		detail = field("path")
	case "web_fetch":
		detail = field("url")
	case "grep_files", "glob_files":
		detail = field("pattern")
	case "search", "web_search":
		detail = field("query")
	case "subagent":
		if !carried && nested["agent"] != nil {
			fields = nested
		}
		detail = field("agent")
	case "toolbox", "vision", "read_tool_result":
		// These tools have no ordinary scalar target.
	case "shell", "run_command", "monitor", "write_file", "edit_file", "ask_user_question", "install_skill":
		return true
	default:
		if !carried {
			return true
		}
		// A toolbox run of an unknown tool still names the requested operation.
		detail, name = name, "toolbox"
	}
	if detail == "" && (carried || name == "toolbox") {
		return false
	}
	report(id, name, safeCallText(detail, 4096))
	return detail != ""
}

func readGatewaySearchReply(ctx context.Context, body io.Reader, emit func(string), name, search, credential string, history ...model.Message) (model.Message, error) {
	trace := debugtrace.OpenContext(ctx, "")
	defer trace.Close()
	report := model.HostedToolEventFrom(ctx)
	progress := streamProgress{firstOutput: traceOutput(body), report: model.StreamProgressFrom(ctx)}
	preview := model.ToolPreviewFrom(ctx)
	provisional := model.ProvisionalToolFrom(ctx)
	var activePreview string
	clearPreview := func() {
		if activePreview != "" {
			preview("", "")
			activePreview = ""
		}
	}
	defer clearPreview()
	var replay gatewayReplay
	previous, _ := ctx.Value(recoveredToolIDsKey{}).(map[string]bool)
	pendingHosted := map[string]model.Call{}
	defer func() {
		if report != nil {
			for id, call := range pendingHosted {
				if !previous[id] && call.HostedName != "" {
					report(call, "error", "")
				}
			}
		}
	}()
	ids := newGatewayCallIDs(ctx, history)
	seen := map[string]int{}
	var duplicateID bool
	hasHosted := false
	var novelIDs []string
	novel, repeated := map[string]bool{}, map[string]bool{}
	var zero model.Message
	reader := newEventReader(body, "gateway")
	var text strings.Builder
	capture, _ := ctx.Value(visionCaptureKey{}).(*visionCapture)
	offset := func() int {
		if capture != nil {
			return capture.observed
		}
		return text.Len()
	}
	finishReplay := func() ([]json.RawMessage, error) {
		if capture != nil && capture.observed > text.Len() {
			// Truncated Vision evidence is discarded and never replayed.
			return nil, nil
		}
		return replay.finish(text.String())
	}
	var generation, served string
	var calls []model.Call
	type pending struct {
		name      string
		source    string
		args      strings.Builder
		ended     bool
		invalid   bool
		previewed bool
		labeled   bool
	}
	inputs := map[string]*pending{}
	var inputOrder []string
	var startCount int
	var failure gatewayFailure
	var recovery model.ToolRecovery
	var sawHosted bool
	observeTool := func(toolName string, hosted bool) {
		sawHosted = sawHosted || hosted
		switch {
		case model.IsProviderSearchAlias(toolName) || (hosted && toolName == "web_search"):
			if recovery != model.ReconcileProviderTool {
				recovery = model.RepeatProviderSearch
			}
		default:
			if hosted {
				recovery = model.ReconcileProviderTool
			} else if recovery == "" {
				recovery = model.RegenerateLocalTool
			}
		}
	}
	reconciling := model.ToolRecoveryFrom(ctx) == model.ReconcileProviderTool
	routeFailure := func(reason string, err error) error {
		var retry *model.RetryFailure
		if errors.As(err, &retry) && retry.Cause == "content_filter" {
			reason = "content-filter"
		}
		failed := &GatewayStreamFailure{cause: err, route: safeCallText(name, 64), finish: reason, detail: failure.detail, sawContent: text.Len() > 0, sawTool: recovery != "", sawHosted: sawHosted, ToolRecovery: recovery}
		if len(novel)+len(repeated) > 0 && !duplicateID && len(inputs) == 0 && len(pendingHosted) == 0 && reason != "" {
			// Only a wholly provider-executed batch is confirmed. Mixed
			// batches keep the provider action's recovery policy even though
			// the local calls never ran.
			if len(calls) == 0 {
				failed.ToolRecovery = model.ContinueConfirmedTool
			}
			if len(novel) > 0 {
				parts, replayErr := finishReplay()
				if replayErr != nil {
					return replayErr
				}
				failed.Confirmed = &model.GatewayReplay{Model: name, Parts: selectGatewayToolParts(parts, novel, true), RecoveredIDs: novelIDs}
			}
		}
		return failed
	}
	traceEnd := func(cause, reason string) {
		trace.Line("stream", "termination cause=%s finish_reason=%s", cause, reason)
		if b, ok := body.(*tracedBody); ok {
			row := &b.trace.call
			trace.Line("gateway", "event=sse_termination turn_id=%d step_id=%d cause=%s finish_reason=%s", row.TurnID, row.StepID, cause, reason)
		}
	}
	incomplete := func(cause string) (model.Message, error) {
		traceEnd(cause, "(none)")
		if failure.rank > gatewayUncoded {
			return zero, routeFailure("error", failure.err)
		}
		return zero, routeFailure("", incompleteStream())
	}
	for {
		data, err := reader.next()
		if ctx.Err() != nil {
			traceEnd("cancellation", "(none)")
			return zero, ctx.Err()
		}
		if err == io.EOF {
			return incomplete("eof_without_finish")
		}
		if err == nil && data == "[DONE]" {
			return incomplete("done_without_finish")
		}
		if err != nil {
			traceEnd("read_failure", "(none)")
			return zero, routeFailure("", streamReadFailure(err))
		}
		var event struct {
			Type, ID, Delta, Kind   string
			ToolName                json.RawMessage
			ModelID                 json.RawMessage
			ToolCallID, Preliminary json.RawMessage
			ProviderMetadata        json.RawMessage
			ProviderExecuted        json.RawMessage
			Input, Result           json.RawMessage
			FinishReason            json.RawMessage
			Usage                   struct {
				InputTokens  struct{ Total, CacheRead, CacheWrite *int64 }
				OutputTokens struct{ Total, Reasoning *int64 }
			}
		}
		if err := validateStreamEvent(data); err != nil {
			if errors.Is(err, errInvalid) {
				if err == errStreamTooDeep {
					trace.Line("sse", "event type=too_deep bytes=%d max_depth=%d", len(data), maxStreamEventDepth)
				} else {
					trace.Line("sse", "event type=duplicate_key bytes=%d", len(data))
				}
				return zero, StreamDecodeError("InvalidGatewaySseEvent")
			}
			trace.Line("sse", "event type=invalid bytes=%d preview=<invalid-json>", len(data))
			return zero, routeFailure("", err)
		}
		if trace.Enabled("sse") {
			kind, preview := gatewayEventPreview(data)
			trace.Line("sse", "event type=%s bytes=%d preview=%s", kind, len(data), preview)
		}
		// A metadata-only frame can still identify the generation.
		decodeErr := json.Unmarshal([]byte(data), &event)
		if generation == "" {
			generation = gatewayGenerationID(event.ProviderMetadata)
		}
		if event.Type == "" {
			continue
		}
		if decodeErr != nil {
			return zero, errInvalid
		}
		var toolName string
		if len(event.ToolName) != 0 && json.Unmarshal(event.ToolName, &toolName) != nil {
			return zero, errInvalid
		}
		if reconciling && (event.Type == "tool-input-start" || event.Type == "tool-call") {
			return zero, ToolReviewRequired("unexpected tool call during reconciliation")
		}
		sourceID := event.ID
		hostedOnWire := string(event.ProviderExecuted) == "true" ||
			len(event.ProviderExecuted) == 0 && search != "" && toolName == search
		switch event.Type {
		case "tool-input-start":
			event.ID = ids.start(event.ID, hostedOnWire)
		case "tool-input-delta", "tool-input-end":
			if id, ok := ids.stream[event.ID]; ok {
				event.ID = id
			}
		}
		switch event.Type {
		case "tool-input-start", "tool-input-delta", "tool-input-end":
			if len(event.ID) <= maxToolIDBytes && strings.Trim(event.ID, " \t\r\n") != "" {
				part, err := replay.observeTool(event.ID, event.ProviderMetadata)
				if err != nil {
					return zero, err
				}
				// Match fx's bounded record of distinct starts. Completion order
				// cannot prove which parallel call was cut by the output limit.
				if event.Type == "tool-input-start" && toolName != "" && part.startOrder == 0 && startCount < maxRecordedToolStarts {
					startCount++
					part.startOrder = startCount
				}
			}
		}
		switch event.Type {
		case "custom":
			if event.Kind == "openai.compaction" {
				opts, _, _, err := gatewayOptions(event.ProviderMetadata)
				if err != nil || opts == nil {
					return zero, errGatewayState
				}
				replay.tool(object{"type": "custom", "kind": event.Kind, "providerOptions": opts})
			}
		case "response-metadata":
			if served == "" {
				var id string
				if json.Unmarshal(event.ModelID, &id) == nil && len(id) <= 1024 {
					served = id
				}
			}
		case "reasoning-start", "reasoning-delta", "reasoning-end", "text-start", "text-delta", "text-end":
			separated, err := replay.segment(event.Type, event.ID, event.Delta, offset(), event.ProviderMetadata)
			if err != nil {
				return zero, err
			}
			if event.Type == "reasoning-delta" {
				progress.add(&progress.reasoning, event.Delta)
			}
			if event.Type == "text-delta" && event.Delta != "" {
				if separated {
					text.WriteString(capture.prefix("\n\n"))
					if emit != nil {
						emit("\n\n")
					}
				}
				text.WriteString(capture.prefix(event.Delta))
				if emit != nil {
					emit(event.Delta)
				}
			}
		case "tool-input-start":
			observeTool(toolName, hostedOnWire)
			progress.started()
			if event.ID != "" {
				if input := inputs[event.ID]; input == nil {
					input = &pending{name: toolName, source: sourceID}
					// Reserve this position while a toolbox call waits for its operation.
					if provisional != nil && !hostedOnWire && toolName == "toolbox" && len(event.ID) <= maxToolIDBytes {
						provisional(event.ID, "", "")
					}
					input.labeled = hostedOnWire || provisional == nil || reportProvisional(provisional, event.ID, toolName, "")
					inputs[event.ID] = input
					inputOrder = append(inputOrder, event.ID)
				} else if input.name != toolName || input.ended {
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
					needsLabel := provisional != nil && !input.labeled
					needsPreview := preview != nil && !input.previewed
					if (needsLabel || needsPreview) && !input.invalid && before < previewLimit && strings.Contains(event.Delta, `"`) {
						raw := input.args.String()
						prefix := raw[:min(len(raw), previewLimit)]
						if needsLabel {
							input.labeled = reportProvisional(provisional, event.ID, input.name, prefix)
						}
						if needsPreview {
							input.previewed = preview(input.name, prefix)
						}
						if needsPreview && input.previewed {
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
			if len(event.ToolCallID) != 0 && (string(event.ToolCallID) == "null" || json.Unmarshal(event.ToolCallID, &id) != nil) {
				return zero, errors.New("MalformedAuthoritativeToolIdentity")
			}
			source := id
			id = ids.call(id, hostedOnWire)
			raw := string(event.Input)
			if strings.HasPrefix(raw, "\"") {
				if json.Unmarshal(event.Input, &raw) != nil {
					return zero, errInvalid
				}
			}
			inputID := id
			if inputs[id] == nil && len(event.Input) != 0 && toolName != "" && len(inputs) != 0 {
				for _, candidate := range inputOrder {
					input := inputs[candidate]
					if input != nil && input.ended && !input.invalid && input.name == toolName && gatewayArgumentsEqual(input.args.String(), raw) {
						inputID = candidate
						break
					}
				}
			}
			// Saved-output searches can arrive as a batch. Keep the preview
			// through each call until the response settles or a new preview replaces it.
			if inputID == activePreview && (inputs[inputID] == nil || inputs[inputID].name != "read_tool_result") {
				clearPreview()
			}
			if input := inputs[inputID]; input != nil {
				if len(event.ToolName) == 0 {
					toolName = input.name
				} else if toolName != input.name {
					return zero, errors.New("MalformedProviderResultIdentity")
				}
				if len(event.Input) == 0 && input.ended && !input.invalid && input.name == toolName {
					raw = input.args.String()
				}
				delete(inputs, inputID)
				delete(ids.open, input.source)
				for len(inputOrder) > 0 && inputs[inputOrder[0]] == nil {
					inputOrder = inputOrder[1:]
				}
			}
			expectedSearch := search != "" && toolName == search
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
			if len(id) > maxToolIDBytes || toolName == "" || len(toolName) > maxToolIDBytes {
				return zero, errors.New("MalformedAuthoritativeToolIdentity")
			}
			seen[id]++
			if seen[id] > 1 {
				duplicateID = true
			}
			part, err := replay.observeTool(inputID, event.ProviderMetadata)
			if err != nil {
				return zero, err
			}
			if inputID != id {
				replay.tools[id] = part
			}
			delete(replay.latest, segmentKey{"text", ""})
			observeTool(toolName, hosted)
			if provisional != nil {
				if inputID != "" && (inputID != id || hosted) {
					provisional(inputID, "", "")
				}
				if !hosted {
					reportProvisional(provisional, id, toolName, raw[:min(len(raw), 16<<10)])
				}
			}
			if hosted {
				call := model.Call{ID: id, Name: toolName, Arguments: raw}
				if !jsonwire.ValidWithinDepth(raw, 256) {
					return zero, errors.New("MalformedProviderToolArguments")
				}
				part.wire = object{"type": "tool-call", "toolCallId": id, "toolName": call.Name, "input": json.RawMessage(call.Arguments), "providerExecuted": true}
				replay.needed = true
				display := call
				if expectedSearch {
					display.Name, display.HostedName = "web_search", call.Name
					if report != nil && !previous[id] {
						report(display, "started", "")
					}
				}
				pendingHosted[id] = display
				hasHosted = true
				continue
			}
			part.wire = object{"type": "gx-local-call", "index": len(calls)}
			call := functionCall(id, toolName, raw, 256)
			if source != id && inputID == id {
				ids.restoreRepeat(source, &call)
			}
			calls = append(calls, call)
		case "tool-result":
			var id string
			_ = json.Unmarshal(event.ToolCallID, &id)
			call, ok := pendingHosted[id]
			if !ok || seen[id] != 1 || len(event.Result) == 0 || string(event.Result) == "null" {
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			name := cmp.Or(call.HostedName, call.Name)
			if toolName != "" && toolName != name {
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			switch string(event.Preliminary) {
			case "true":
				continue
			case "", "false":
			default:
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			replay.tool(object{"type": "tool-result", "toolCallId": id, "toolName": name, "output": object{"type": "json", "value": event.Result}})
			delete(pendingHosted, id)
			if previous[id] {
				repeated[id] = true
			} else {
				novel[id] = true
				novelIDs = append(novelIDs, id)
			}
			if report != nil && !previous[id] && call.HostedName != "" {
				output := model.GatewayResultOutput{Value: event.Result}
				report(call, output.ToolStatus(), string(event.Result))
			}
		case "error":
			failure.observe(gatewayErrorEvent(data, credential))
		case "finish":
			var fields gatewayObject
			_ = json.Unmarshal(event.FinishReason, &fields)
			reason := fields.str("unified")
			switch reason {
			case "stop", "length", "tool-calls", "content-filter", "error", "other":
				traceEnd("valid_finish", reason)
			default:
				return incomplete("invalid_finish")
			}
			if b, ok := body.(*tracedBody); ok {
				b.trace.call.ProviderStopReason = safeCallText(fields.str("raw"), 48)
			}
			if err := failure.finish(data, reason); err != nil {
				if failure.detail == "" && reason == "error" {
					var finish gatewayObject
					_ = json.Unmarshal([]byte(data), &finish)
					source, code := finish.eventCode()
					failure.detail = finish.eventDetail(source, code, credential)
				}
				streamErr := routeFailure(reason, err)
				if f, ok := streamErr.(*GatewayStreamFailure); ok {
					f.ErrorFinish = reason == "error"
				}
				if reason == "error" && fields.str("raw") == "MALFORMED_FUNCTION_CALL" && failure.rank <= gatewayTransient {
					if reconciling {
						return zero, ToolReviewRequired("malformed tool call during reconciliation")
					}
					if f, ok := streamErr.(*GatewayStreamFailure); ok && f.ToolRecovery != model.ReconcileProviderTool {
						malformed := &MalformedFunctionCall{Count: len(seen)}
						for _, call := range calls {
							malformed.Names = append(malformed.Names, call.Name)
						}
						f.cause = malformed
					}
				}
				return zero, streamErr
			}
			if duplicateID {
				return zero, errors.New("MalformedAuthoritativeToolIdentity")
			}
			if len(pendingHosted) > 0 {
				return zero, errors.New("MalformedProviderResultIdentity")
			}
			msg := assistantReply(text.String(), generation, name, served)
			if reason == "length" {
				cut := &model.OutputCut{ProviderExecuted: hasHosted}
				calls = replay.completeBeforeCut(calls, startCount, cut)
				for _, id := range inputOrder {
					if input := inputs[id]; input != nil {
						cut.Skipped++
						if cut.FirstTool == "" {
							cut.FirstTool = input.name
						}
					}
				}
				msg.OutputCut = cut
			}
			parts, err := finishReplay()
			// A length cutoff can interrupt a signed replay part. Resume with
			// the completed calls even when its private state is incomplete.
			if err != nil && reason != "length" {
				return zero, err
			}
			if len(repeated) > 0 {
				parts = selectGatewayToolParts(parts, repeated, false)
				trace.Line("agent", "event=provider_tool_recovery_duplicate_suppressed tool_call_count=%d", len(repeated))
				msg.DuplicateHostedStep = reason == "tool-calls" && len(novel) == 0 && len(calls) == 0 && strings.TrimSpace(msg.Content) == ""
			}
			if len(parts) > 0 {
				msg.Gateway = &model.GatewayReplay{Model: name, Parts: parts, Continue: len(novel) > 0 && reason == "tool-calls"}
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
			complete := func(err error) (model.Message, error) {
				var turn, step uint64
				attempt := 1
				if b, ok := body.(*tracedBody); ok {
					turn, step = b.trace.call.TurnID, b.trace.call.StepID
					attempt = max(1, b.trace.gatewayAttempt)
				}
				trace.Line("gateway", "event=stream_complete turn_id=%d step_id=%d attempt=%d finish_reason=%s content_bytes=%d tool_call_count=%d tool_calls=%d", turn, step, attempt, reason, len(msg.Content), len(calls), len(calls))
				return msg, err
			}
			if vendor, ok := ctx.Value(gatewayCompactionKey{}).(string); ok {
				if (reason != "stop" && reason != "other") ||
					len(calls) != 0 || len(inputs) != 0 || !gatewayCompactionBlock(parts, vendor) {
					return zero, errors.New("gateway did not return a complete compaction block")
				}
				return complete(nil)
			}
			switch reason {
			case "other":
				if len(calls) != 0 || hasHosted {
					return zero, errInvalid
				}
				raw := fields.str("raw")
				bytes := []byte(raw[:min(len(raw), 48)])
				for i, b := range bytes {
					if b < 0x20 || b > 0x7e {
						bytes[i] = '?'
					}
				}
				raw = string(bytes)
				msg.OtherFinish = &raw
				if b, ok := body.(*tracedBody); ok {
					b.trace.call.ProviderStopReason = raw
				}
				return complete(nil)
			case "stop", "tool-calls":
				if reason == "stop" && len(calls) > 0 || reason == "tool-calls" && len(calls) == 0 && !hasHosted {
					return zero, errInvalid
				}
				return complete(nil)
			case "length":
				return complete(model.ErrOutputLimit)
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
func gatewayAccessDiagnostic(status int, raw []byte, credential string) (detail string, noPass bool) {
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
	title := "API request failed"
	if status == 401 || status == 403 {
		title = "API access denied"
	}
	detail = fmt.Sprintf("%s · HTTP %d", title, status)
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
