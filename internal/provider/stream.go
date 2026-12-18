package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"gx/internal/model"
)

var errIncomplete = errors.New("incomplete provider stream")
var errInvalid = errors.New("invalid provider stream")

const maxStream = 64 << 20
const maxToolIDBytes = 256

// fx records at most 64 starts to establish call order after a cutoff.
const maxRecordedToolStarts = 64

// A tool can be confirmed only by a subsequent recorded start.
func confirmedBeforeCut(starts int) int {
	return max(0, min(starts, maxRecordedToolStarts)-1)
}

const (
	maxResponsesToolCalls     = 128
	maxResponsesIdentityBytes = 1024
	maxResponsesArgumentBytes = 4 << 20
	maxResponsesStateBytes    = 4 << 20
)

func responsesLimitError(protocol, code string) StreamDecodeError {
	switch protocol {
	case "codex":
		return StreamDecodeError("OpenAICodex" + code)
	case "grok":
		return StreamDecodeError("XaiGrok" + code)
	default:
		return StreamDecodeError(code)
	}
}

type callParts struct {
	previewed, labeled bool
	provisionalID      string
	id, name, itemID   string
	arguments          strings.Builder
	complete           bool
}
type textKey struct{ item, part int }
type textPart struct {
	digest   hash.Hash
	observed int
	data     strings.Builder
	kind     string
	done     bool
}
type stream struct {
	preview        model.ToolPreview
	provisional    model.ProvisionalTool
	activePreview  *callParts
	previewIDs     *gatewayCallIDs
	priorIDs       map[string]bool
	protocol       string
	visionCapture  *visionCapture
	progress       streamProgress
	summary        model.ReasoningSummarySink
	parts          map[textKey]*textPart
	itemIndices    map[[2]string]int
	itemIDs        map[int]string
	kinds          map[int]string
	spans          map[int]responseSpan
	lastText       textKey
	hasText        bool
	reasoning      map[int]json.RawMessage
	reasoningBytes int
	emit           func(string)
	text           strings.Builder

	callOrder                                   []int
	calls                                       map[int]*callParts
	finish                                      string
	usage                                       chatUsageState
	chatReasoning                               chatReasoning
	generationID, responseModel, requestedModel string
}

// Only Responses announces tool starts. Chat fragments can provide a
// display target but cannot establish a call that survived a cutoff.
func (s *stream) previewCall(c *callParts) {
	id := c.provisionalID
	if id == "" {
		id = c.id
	}
	if id == "" || c.name == "" || (s.preview == nil || c.previewed) && (s.provisional == nil || c.labeled) {
		return
	}
	const limit = 16 << 10
	raw := c.arguments.String()
	prefix := raw[:min(len(raw), limit)]
	if s.provisional != nil && !c.labeled {
		c.labeled = reportProvisional(s.provisional, id, c.name, prefix)
	}
	if s.preview != nil && !c.previewed && prefix != "" && s.preview(c.name, prefix) {
		c.previewed = true
		s.activePreview = c
	}
	if len(raw) >= limit {
		c.previewed, c.labeled = true, true
	}
}

func (s *stream) clearPreview() {
	if s.activePreview != nil {
		s.preview("", "")
		s.activePreview = nil
	}
}

func (s *stream) call(i int) *callParts {
	if s.calls[i] == nil {
		s.callOrder = append(s.callOrder, i)
		s.calls[i] = &callParts{}
	}
	return s.calls[i]
}
func (s *stream) appendText(text string) {
	s.text.WriteString(s.visionCapture.prefix(text))
	if s.emit != nil && text != "" {
		s.emit(text)
	}
}

// Final snapshots can repeat earlier deltas at the part, item and response level.
func (s *stream) content(key textKey, kind, text string, final bool) error {
	if err := s.identify(key.item, "message", ""); err != nil {
		return err
	}
	part := s.parts[key]
	if part == nil {
		part = &textPart{kind: kind}
		s.parts[key] = part
	}
	if part.kind != kind {
		return errInvalid
	}
	if final && part.digest != nil {
		if len(text) < part.observed {
			return errInvalid
		}
		prefix := sha256.Sum256([]byte(text[:part.observed]))
		if !bytes.Equal(prefix[:], part.digest.Sum(nil)) {
			return errInvalid
		}
		text = text[part.observed:]
	} else if final {
		rest, ok := strings.CutPrefix(text, part.data.String())
		if !ok {
			return errInvalid
		}
		text = rest
	}
	if part.done && text != "" {
		return errInvalid
	}
	if text != "" {
		if s.hasText && (key.item < s.lastText.item || key.item == s.lastText.item && key.part < s.lastText.part) {
			return errInvalid
		}
		span := s.spans[key.item]
		if s.hasText && key.item != s.lastText.item {
			s.appendText("\n\n")
		}
		if span.Length == 0 {
			span.Offset = s.text.Len()
		}
		span.Length += len(text)
		s.spans[key.item] = span
		s.hasText = true
		s.lastText = key
		s.appendText(text)
		if s.visionCapture != nil {
			if part.digest == nil {
				part.digest = sha256.New()
			}
			part.digest.Write([]byte(text))
			part.observed += len(text)
		} else {
			part.data.WriteString(text)
		}
	}
	part.done = part.done || final
	return nil
}

func readModelStreamContext(ctx context.Context, body io.Reader, protocol, requestedModel string, emit func(string), prior *gatewayCallIDs, capture *visionCapture) (model.Message, error) {
	s := stream{protocol: protocol, visionCapture: capture, progress: streamProgress{firstOutput: traceOutput(body), report: model.StreamProgressFrom(ctx)}, summary: model.ReasoningSummaryFrom(ctx), requestedModel: requestedModel, reasoning: map[int]json.RawMessage{}, emit: emit, parts: map[textKey]*textPart{}, spans: map[int]responseSpan{}, kinds: map[int]string{}, itemIDs: map[int]string{}, itemIndices: map[[2]string]int{}, calls: map[int]*callParts{}}
	reader := newEventReader(body, protocol)
	responses := protocol == "codex" || protocol == "grok" || protocol == "openai-responses"
	if capture == nil {
		s.preview = model.ToolPreviewFrom(ctx)
		if responses {
			s.provisional = model.ProvisionalToolFrom(ctx)
			if s.preview != nil || s.provisional != nil {
				// Each start needs its own identity, even if the response ends
				// before this call can be admitted. Leave the session IDs untouched.
				s.previewIDs = &gatewayCallIDs{}
				if prior != nil {
					s.priorIDs = prior.taken
				}
			}
		}
		defer s.clearPreview()
	}
	jsonBytes := 0
	for count := 0; ; count++ {
		data, err := reader.next()
		if err == io.EOF {
			if responses {
				return model.Message{}, incompleteStream()
			}
			if err := s.chatFinish(); err != nil {
				return model.Message{}, err
			}
			return s.result(prior)
		}
		if err != nil {
			return model.Message{}, streamReadFailure(err)
		}
		var done bool
		if responses {
			if data == "[DONE]" {
				return model.Message{}, incompleteStream()
			}
			if count >= 100000 || protocol == "codex" && len(data) > maxStream-jsonBytes {
				return model.Message{}, responsesLimitError(protocol, "ResourceLimitExceeded")
			}
			if protocol == "codex" {
				jsonBytes += len(data)
			}
			done, err = s.responsesEvent(data)
		} else {
			if count >= 100000 {
				return model.Message{}, StreamDecodeError("TooManyEvents")
			}
			done, err = s.chatEvent(data)
		}
		if err != nil {
			return model.Message{}, err
		}
		if done {
			return s.result(prior)
		}
	}
}

func (s *stream) result(prior *gatewayCallIDs) (model.Message, error) {
	msg := assistantReply(s.text.String(), s.generationID, s.requestedModel, s.responseModel)
	if s.usage.counts[0] != nil || s.usage.counts[1] != nil || s.usage.cacheRead != nil || s.usage.cacheWrite != nil || s.usage.reasoning != nil {
		msg.Usage = &model.Usage{Input: s.usage.counts[0], Output: s.usage.counts[1], CacheRead: s.usage.cacheRead, CacheWrite: s.usage.cacheWrite, Reasoning: s.usage.reasoning}
	}
	parts, err := s.responsesReplay()
	if err != nil {
		return model.Message{}, err
	}
	if parts != "" {
		msg.Codex = &model.CodexReplay{Parts: parts}
	}
	keys := slices.Sorted(maps.Keys(s.calls))
	confirmed := 0
	if s.finish == "length" {
		msg.OutputCut = &model.OutputCut{}
		// Chat deltas carry fragments by index, without a tool-start event.
		// Only Responses announces calls separately from their arguments.
		switch s.protocol {
		case "codex", "grok", "openai-responses":
			keys = s.callOrder
			confirmed = confirmedBeforeCut(len(keys))
		}
	}
	for position, k := range keys {
		c := s.calls[k]
		args := strings.TrimSpace(c.arguments.String())
		if msg.OutputCut != nil && (position >= confirmed || c.name == "" || !strings.HasPrefix(args, "{") || !validAnthropicJSON(args)) {
			msg.OutputCut.Skipped++
			if msg.OutputCut.FirstTool == "" {
				msg.OutputCut.FirstTool = c.name
			}
			continue
		}
		if c.name == "" {
			return model.Message{}, errInvalid
		}
		call := functionCall(c.id, c.name, c.arguments.String(), 256)
		call.ProvisionalID = c.provisionalID
		msg.Calls = append(msg.Calls, call)
	}
	assignReplyCallIDs(msg.Calls, prior)
	for i := range msg.Calls {
		if msg.Calls[i].ProvisionalID == msg.Calls[i].ID {
			msg.Calls[i].ProvisionalID = ""
		}
	}
	if msg.OutputCut == nil || msg.OutputCut.Skipped == 0 {
		var err error
		msg.Chat, err = s.chatReasoning.replay(msg.Calls)
		if err != nil {
			return model.Message{}, err
		}
	}
	if msg.OutputCut != nil {
		return msg, model.ErrOutputLimit
	}
	return msg, nil
}

// Stream indexes identify calls as they arrive. Once admitted, every call
// needs its own ID in the assistant message and in the matching tool result.
func assignReplyCallIDs(calls []model.Call, prior *gatewayCallIDs) {
	if len(calls) == 0 {
		return
	}
	// Reserve source IDs from this entire batch so a generated ID cannot
	// displace a valid ID that appears later in the same reply.
	reserved := make(map[string]bool, len(calls))
	for _, call := range calls {
		reserved[call.ID] = true
	}
	var taken map[string]bool
	if prior != nil {
		taken = prior.taken
	}
	used := make(map[string]bool, len(calls))
	next := 1
	for i := range calls {
		call := &calls[i]
		source := call.ID
		if len(source) <= maxToolIDBytes && strings.Trim(source, " \t\r\n") != "" && !used[source] {
			if prior != nil && taken[source] {
				prior.restoreRepeat(source, call)
			}
			if !taken[source] || call.GatewayRepeatOf == source {
				used[source] = true
				continue
			}
		}
		for {
			id := "gx_call_" + strconv.Itoa(next)
			next++
			if !taken[id] && !reserved[id] {
				call.ID = id
				break
			}
		}
	}
}

type contentPart struct{ Type, Text, Refusal string }

type responseItem struct {
	Raw                    json.RawMessage `json:"-"`
	Phase                  string
	Encrypted              *string `json:"encrypted_content"`
	Type, ID, Name, Status string
	Arguments              json.RawMessage
	CallID                 string `json:"call_id"`
	Content                []contentPart
}

// Keep the complete encrypted item, including fields added by the provider.
func (v *responseItem) UnmarshalJSON(raw []byte) error {
	type fields responseItem
	if err := json.Unmarshal(raw, (*fields)(v)); err != nil {
		return err
	}
	if v.Type == "reasoning" && v.Encrypted != nil {
		v.Raw = bytes.Clone(raw)
	}
	return nil
}

func sameReasoningItem(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	value := func(raw json.RawMessage) any {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var parsed any
		// Both items have already been decoded as Responses events.
		_ = dec.Decode(&parsed)
		return parsed
	}
	return reflect.DeepEqual(value(a), value(b))
}

type responseSpan struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	Phase  string `json:"phase,omitempty"`
}

func (s *stream) responsesReplay() (string, error) {
	if s.visionCapture != nil && s.visionCapture.observed > s.text.Len() || len(s.reasoning) == 0 && len(s.spans) == 0 {
		return "", nil
	}
	indices := slices.AppendSeq(slices.Collect(maps.Keys(s.reasoning)), maps.Keys(s.spans))
	slices.Sort(indices)
	var parts []json.RawMessage
	for _, i := range indices {
		if r := s.reasoning[i]; r != nil {
			parts = append(parts, r)
			continue
		}
		span := s.spans[i]
		if span.Length == 0 || len(s.spans) == 1 && span.Phase == "" {
			continue
		}
		span.Type = "message"
		raw, err := json.Marshal(span)
		if err != nil {
			return "", err
		}
		parts = append(parts, raw)
	}
	if len(parts) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	if len(raw) > 4<<20 {
		return "", errInvalid
	}
	return string(raw), nil
}

func (s *stream) identify(index int, kind, id string) error {
	if id != "" {
		if prior := s.itemIDs[index]; prior != "" && prior != id {
			return errInvalid
		}
		s.itemIDs[index] = id
	}
	if kind != "" {
		if prior := s.kinds[index]; prior != "" && prior != kind {
			return errInvalid
		}
		s.kinds[index] = kind
	}
	id, kind = s.itemIDs[index], s.kinds[index]
	if id != "" && (kind == "message" || kind == "reasoning") {
		key := [2]string{kind, id}
		if prior, ok := s.itemIndices[key]; ok && prior != index {
			return errInvalid
		}
		s.itemIndices[key] = index
	}
	return nil
}
func (s *stream) finishPart(key textKey, part contentPart) error {
	switch part.Type {
	case "output_text":
		return s.content(key, part.Type, part.Text, true)
	case "refusal":
		return s.content(key, part.Type, part.Refusal, true)
	default:
		return nil
	}
}

func (s *stream) setCallArguments(c *callParts, arguments string, final bool) error {
	if len(arguments) > maxResponsesArgumentBytes {
		return responsesLimitError(s.protocol, "ToolArgumentsTooLarge")
	}
	previous := c.arguments.String()
	if c.complete {
		if previous == arguments || gatewayArgumentsEqual(previous, arguments) {
			return nil
		}
		return StreamDecodeError("ResponsesToolCallConflict")
	}
	if suffix, ok := strings.CutPrefix(arguments, previous); ok {
		c.arguments.WriteString(suffix)
		s.progress.add(&s.progress.arguments, suffix)
	} else {
		c.arguments.Reset()
		c.arguments.WriteString(arguments)
	}
	c.complete = final
	s.previewSnapshot(c, final)
	return nil
}

func (s *stream) previewSnapshot(c *callParts, final bool) {
	if !final {
		s.previewCall(c)
	} else if s.activePreview == c {
		s.clearPreview()
	}

}

func (s *stream) item(i int, item responseItem, final bool) error {
	if err := s.identify(i, item.Type, item.ID); err != nil {
		return err
	}
	switch item.Type {
	case "reasoning":
		if !final || item.Encrypted == nil {
			return nil
		}
		if prior := s.reasoning[i]; prior != nil {
			if !sameReasoningItem(prior, item.Raw) {
				return errInvalid
			}
			return nil
		}
		s.reasoningBytes += len(item.Raw)
		if s.reasoningBytes > 4<<20 {
			return errInvalid
		}
		s.reasoning[i] = item.Raw
	case "function_call":
		if len(item.Name) > maxResponsesIdentityBytes || len(item.ID) > maxResponsesIdentityBytes || s.calls[i] == nil && len(s.calls) >= maxResponsesToolCalls {
			return responsesLimitError(s.protocol, "ToolCallLimitExceeded")
		}
		existing := s.calls[i] != nil
		// Only output_item.added can introduce a tool. A terminal snapshot
		// may finalize arguments but cannot authorize a previously unseen call.
		if final && !existing {
			return StreamDecodeError("ResponsesToolCallConflict")
		}
		if item.Name != "" {
			s.progress.started()
		}
		if len(item.CallID) > maxToolIDBytes {
			item.CallID = ""
		}
		c := s.call(i)
		if c.itemID != "" && item.ID != "" && c.itemID != item.ID || c.id != "" && item.CallID != "" && c.id != item.CallID || c.name != "" && item.Name != "" && c.name != item.Name {
			return errInvalid
		}
		if item.ID != "" {
			c.itemID = item.ID
		}
		if item.CallID != "" {
			c.id = item.CallID
		}
		if item.Name != "" {
			c.name = item.Name
		}
		if final && s.finish != "length" && item.Status != "" && item.Status != "completed" {
			return errIncomplete
		}
		if existing && !final {
			return nil
		}
		if !existing && s.previewIDs != nil {
			if s.previewIDs.taken == nil {
				s.previewIDs.taken = make(map[string]bool, len(s.priorIDs))
				maps.Copy(s.previewIDs.taken, s.priorIDs)
			}
			c.provisionalID = s.previewIDs.assign(c.id, false)
		}
		if item.Arguments == nil {
			// The snapshot may contain only identity and status.
			c.complete = c.complete || final
			s.previewSnapshot(c, final)
			return nil
		}
		var arguments string
		if item.Arguments[0] != '"' || json.Unmarshal(item.Arguments, &arguments) != nil {
			return errInvalid
		}
		return s.setCallArguments(c, arguments, final)
	case "message":
		span := s.spans[i]
		if item.Phase == "commentary" || item.Phase == "final_answer" {
			if span.Phase != "" && span.Phase != item.Phase {
				return errInvalid
			}
			span.Phase = item.Phase
		}
		s.spans[i] = span
		if !final || item.Content == nil {
			return nil
		}
		for j, p := range item.Content {
			if err := s.finishPart(textKey{i, j}, p); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *stream) responsesEvent(data string) (bool, error) {
	var e struct {
		Type, Delta, Text, Arguments, Refusal string
		Code, Message                         string
		Error                                 json.RawMessage
		ContentIndex                          int `json:"content_index"`
		Part                                  contentPart
		OutputIndex                           *int   `json:"output_index"`
		ItemID                                string `json:"item_id"`
		Item                                  responseItem
		Response                              *struct {
			ID, Model  json.RawMessage
			Status     string
			Incomplete *struct{ Reason string } `json:"incomplete_details"`
			Error      json.RawMessage
			Output     []responseItem
			Usage      struct {
				Input         *int64          `json:"input_tokens"`
				Output        *int64          `json:"output_tokens"`
				Details       json.RawMessage `json:"input_tokens_details"`
				OutputDetails json.RawMessage `json:"output_tokens_details"`
			}
		}
	}
	if err := decodeStreamEvent(data, &e); err != nil {
		return false, err
	}
	index := 0
	if e.OutputIndex != nil {
		index = *e.OutputIndex
	}
	if e.Type == "" || index < 0 || e.ContentIndex < 0 {
		return false, errInvalid
	}
	if err := s.identify(index, "", e.ItemID); err != nil {
		return false, err
	}
	key := textKey{index, e.ContentIndex}
	// Responses servers can send the same terminal metadata under response.done.
	switch e.Type {
	case "response.completed", "response.done", "response.failed", "response.incomplete":
		if e.Response == nil {
			return false, errInvalid
		}
		// Responses reports the served identity on its terminal snapshot.
		// Optional non-string metadata is ignored by the reference reader.
		_ = json.Unmarshal(e.Response.ID, &s.generationID)
		_ = json.Unmarshal(e.Response.Model, &s.responseModel)
		status := e.Response.Status
		if e.Type == "response.done" {
			if status == "" {
				switch {
				case len(e.Response.Error) != 0 && string(e.Response.Error) != "null":
					status = "failed"
				case e.Response.Incomplete != nil:
					status = "incomplete"
				default:
					status = "completed"
				}
			}
			switch status {
			case "cancelled":
				return false, serverFailure(errors.New("provider cancelled the response"))
			case "completed", "incomplete", "failed":
				e.Type = "response." + status
			default:
				return false, errInvalid
			}
		} else if status != "" && e.Type != "response."+status {
			return false, errInvalid
		}
	}
	switch e.Type {
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.reasoning_summary_part.done":
		if e.OutputIndex != nil {
			if err := s.identify(index, "reasoning", e.ItemID); err != nil {
				return false, err
			}
		}
		if e.Type == "response.reasoning_summary_part.done" {
			if s.summary != nil {
				s.summary("\n\n")
			}
			return false, nil
		}
		s.progress.add(&s.progress.reasoning, e.Delta)
		if e.Type == "response.reasoning_summary_text.delta" && e.Delta != "" && s.summary != nil {
			s.summary(e.Delta)
		}
		return false, nil
	case "response.output_text.delta", "response.refusal.delta", "response.output_text.done", "response.refusal.done", "response.content_part.done":
		if err := s.identify(index, "message", e.ItemID); err != nil {
			return false, err
		}
		switch e.Type {
		case "response.content_part.done":
			return false, s.finishPart(key, e.Part)
		case "response.output_text.delta":
			return false, s.content(key, "output_text", e.Delta, false)
		case "response.refusal.delta":
			return false, s.content(key, "refusal", e.Delta, false)
		case "response.output_text.done":
			return false, s.content(key, "output_text", e.Text, true)
		default:
			return false, s.content(key, "refusal", e.Refusal, true)
		}
	case "response.output_item.added", "response.output_item.done":
		if e.Item.Type == "function_call" && (e.OutputIndex == nil || e.Type == "response.output_item.added" && e.Item.Name == "") {
			return false, nil
		}
		return false, s.item(index, e.Item, e.Type == "response.output_item.done")
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		if err := s.identify(index, "function_call", e.ItemID); err != nil {
			return false, err
		}
		c := s.calls[index]
		if c == nil {
			if e.Type == "response.function_call_arguments.delta" {
				return false, nil
			}
			return false, StreamDecodeError("ResponsesToolCallConflict")
		}
		if len(e.ItemID) > maxResponsesIdentityBytes {
			return false, responsesLimitError(s.protocol, "ToolCallLimitExceeded")
		}
		if c.itemID != "" && e.ItemID != "" && c.itemID != e.ItemID {
			return false, errInvalid
		}
		if e.Type == "response.function_call_arguments.done" {
			return false, s.setCallArguments(c, e.Arguments, true)
		}
		if c.complete && e.Delta != "" {
			return false, StreamDecodeError("ResponsesToolCallConflict")
		}
		if len(e.Delta) > maxResponsesArgumentBytes-c.arguments.Len() {
			return false, responsesLimitError(s.protocol, "ToolArgumentsTooLarge")
		}
		c.arguments.WriteString(e.Delta)
		if strings.Contains(e.Delta, `"`) || strings.Contains(e.Delta, "}") {
			s.previewCall(c)
		}
		s.progress.add(&s.progress.arguments, e.Delta)
	case "response.completed":
		if err := s.usage.observe(chatUsage{Input: e.Response.Usage.Input, Output: e.Response.Usage.Output}, true); err != nil {
			return false, err
		}
		s.usage.cacheRead, s.usage.cacheWrite = cacheDetails(e.Response.Usage.Details)
		s.usage.reasoning = reasoningDetails(e.Response.Usage.OutputDetails)
		for i, item := range e.Response.Output {
			if err := s.item(i, item, true); err != nil {
				return false, err
			}
		}
		for _, c := range s.calls {
			if !c.complete {
				return false, errIncomplete
			}
		}
		return true, nil
	case "response.failed", "error":
		failure := fmt.Errorf("provider stream ended with %s", e.Type)
		code, detailText := e.Code, e.Message+" "+string(e.Error)
		if e.Type == "response.failed" {
			var detail struct{ Code string }
			_ = json.Unmarshal(e.Response.Error, &detail)
			code = detail.Code
			detailText = string(e.Response.Error)
		}
		if isContextOverflow(code + " " + detailText) {
			return false, model.ErrContextOverflow
		}
		switch code {
		case "server_error":
			return false, serverFailure(failure)
		case "rate_limit_exceeded":
			return false, rateLimitFailure(failure)
		}
		return false, failure
	case "response.incomplete":
		if e.Response.Incomplete != nil && e.Response.Incomplete.Reason == "content_filter" {
			return false, errors.New("provider filtered response")
		}
		if e.Response.Incomplete == nil || e.Response.Incomplete.Reason != "max_output_tokens" {
			return false, serverFailure(errIncomplete)
		}
		// A length-limited snapshot can still finalize earlier arguments.
		// The start order determines which calls are eligible to run.
		s.finish = "length"
		for i, item := range e.Response.Output {
			switch item.Type {
			case "function_call", "message", "reasoning":
			default:
				return false, errIncomplete
			}
			if err := s.item(i, item, true); err != nil {
				return false, err
			}
		}
		for _, kind := range s.kinds {
			if kind != "message" && kind != "reasoning" && kind != "function_call" {
				return false, errIncomplete
			}
		}
		if err := s.usage.observe(chatUsage{Input: e.Response.Usage.Input, Output: e.Response.Usage.Output}, true); err != nil {
			return false, err
		}
		s.usage.cacheRead, s.usage.cacheWrite = cacheDetails(e.Response.Usage.Details)
		s.usage.reasoning = reasoningDetails(e.Response.Usage.OutputDetails)
		return true, nil
	case "response.cancelled":
		return false, fmt.Errorf("provider stream ended with %s", e.Type)
	}
	return false, nil
}
