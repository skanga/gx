package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"gx/internal/model"
)

type anthropicBlock struct {
	kind, id, name, initial string
	initialSize             int
	closed                  bool
	data, signature         strings.Builder
}

type anthropicEvent struct {
	Type    string
	Index   *int
	Message *struct {
		ID    *string
		Model string
		Usage map[string]json.RawMessage
	}
	ContentBlock *struct {
		Type, ID, Name, Text, Thinking, Signature string
		Data                                      *string
		Input                                     json.RawMessage
	} `json:"content_block"`
	Delta *struct {
		Type                      string
		Text, Thinking, Signature *string
		Partial                   *string `json:"partial_json"`
		Stop                      string  `json:"stop_reason"`
	}
	Usage map[string]json.RawMessage
	Error *struct{ Type, Message string }
}

type anthropicReader struct {
	capture                                     *visionCapture
	progress                                    streamProgress
	generationID, requestedModel, responseModel string
	format                                      *ResponseFormat
	started, allowTools                         bool
	emit                                        func(string)
	stop                                        string
	text                                        strings.Builder
	blocks                                      []*anthropicBlock
	calls, thinkingBytes                        int
	usage                                       model.Usage
}

func readAnthropic(body io.Reader, emit func(string), allowTools bool) (model.Message, error) {
	return readAnthropicReply(body, emit, allowTools, nil, "", nil, nil, nil)
}

func readAnthropicReply(body io.Reader, emit func(string), allowTools bool, format *ResponseFormat, requestedModel string, report model.StreamProgress, prior *gatewayCallIDs, capture *visionCapture) (model.Message, error) {
	reader := newEventReader(body)
	reader.eventLimit, reader.streamLimit = 1<<20, 32<<20
	state := anthropicReader{capture: capture, progress: streamProgress{firstOutput: traceOutput(body), report: report}, requestedModel: requestedModel, emit: emit, allowTools: allowTools, format: format}
	for count := 0; count < 100000; count++ {
		data, err := reader.next()
		if err == io.EOF {
			return model.Message{}, incompleteStream()
		}
		if err != nil {
			return model.Message{}, streamReadFailure(err)
		}
		var event anthropicEvent
		if err := decodeStreamEvent(data, &event); err != nil {
			return model.Message{}, err
		}
		if event.Type == "" {
			return model.Message{}, errInvalid
		}
		if err := state.accept(event); err != nil {
			return model.Message{}, err
		}
		if event.Type == "message_stop" {
			return state.finish(prior)
		}
	}
	return model.Message{}, errors.New("too many Anthropic stream events")
}

func (s *anthropicReader) accept(e anthropicEvent) error {
	switch e.Type {
	case "error":
		if e.Error == nil {
			return errInvalid
		}
		err := fmt.Errorf("Anthropic stream error: %q", e.Error.Type)
		switch e.Error.Type {
		case "overloaded_error", "api_error", "timeout_error":
			return serverFailure(err)
		case "rate_limit_error":
			return rateLimitFailure(err)
		case "request_too_large":
			return model.ErrContextOverflow
		case "invalid_request_error":
			if isContextOverflow(e.Error.Message) {
				return model.ErrContextOverflow
			}
		}
		return err
	case "message_start":
		if s.started || e.Message == nil {
			return errInvalid
		}
		if id := e.Message.ID; id != nil {
			if *id == "" || len(*id) > 256 {
				return errInvalid
			}
			s.generationID = *id
		}
		s.responseModel = e.Message.Model
		s.started = true
		return s.updateUsage(e.Message.Usage)
	case "message_stop", "message_delta", "content_block_start", "content_block_delta", "content_block_stop":
		if !s.started {
			return errInvalid
		}
	default:
		return nil
	}
	switch e.Type {
	case "message_stop":
		return nil
	case "message_delta":
		if e.Delta != nil && e.Delta.Stop != "" {
			if s.stop != "" && s.stop != e.Delta.Stop {
				return errInvalid
			}
			s.stop = e.Delta.Stop
		}
		return s.updateUsage(e.Usage)
	case "content_block_start":
		return s.startBlock(e)
	}
	if e.Index == nil || *e.Index < 0 || *e.Index >= len(s.blocks) {
		return errInvalid
	}
	b := s.blocks[*e.Index]
	if b.closed {
		return errInvalid
	}
	if e.Type == "content_block_stop" {
		b.closed = true
		return nil
	}
	d := e.Delta
	if d == nil || d.Type == "" {
		return errInvalid
	}
	if b.kind == "ignored" {
		return nil
	}
	switch d.Type {
	case "text_delta":
		if b.kind != "text" || d.Text == nil {
			return errInvalid
		}
		return s.appendText(*d.Text)
	case "input_json_delta":
		limit := 1 << 20
		if s.format != nil {
			limit = 8 << 20
		}
		if b.kind != "tool_use" || d.Partial == nil || (s.capture == nil && b.data.Len()+len(*d.Partial) > limit) {
			return errInvalid
		}
		b.data.WriteString(s.capture.prefix(*d.Partial))
		s.progress.add(&s.progress.arguments, *d.Partial)
	case "thinking_delta", "signature_delta":
		if b.kind != "thinking" {
			return errInvalid
		}
		if d.Type == "thinking_delta" {
			if d.Thinking != nil {
				s.progress.add(&s.progress.reasoning, *d.Thinking)
			}
			return s.appendThinking(&b.data, d.Thinking)
		}
		return s.appendThinking(&b.signature, d.Signature)
	}
	return nil
}

func (s *anthropicReader) startBlock(e anthropicEvent) error {
	v := e.ContentBlock
	if e.Index == nil || *e.Index != len(s.blocks) || len(s.blocks) >= 1024 || v == nil || v.Type == "" {
		return errInvalid
	}
	b := &anthropicBlock{kind: v.Type}
	s.blocks = append(s.blocks, b)
	switch v.Type {
	case "text":
		return s.appendText(v.Text)
	case "tool_use":
		s.progress.started()
		if s.format != nil {
			if v.Name != s.format.Name || s.calls != 0 {
				return errInvalid
			}
		} else if !s.allowTools || s.calls == 128 || !functionToolName.MatchString(v.Name) {
			return errInvalid
		}
		s.calls++
		if s.capture != nil {
			// Structured tool input supersedes any text preface.
			s.capture.observed = 0
			s.text.Reset()
		}
		b.id, b.name = v.ID, v.Name
		if len(v.Input) > 0 {
			if v.Input[0] != '{' {
				return errInvalid
			}
			b.initialSize = len(v.Input)
			if s.capture != nil {
				v.Input = v.Input[:min(len(v.Input), s.capture.capacity)]
			}
			b.initial = string(v.Input)
		}
	case "redacted_thinking":
		return s.appendThinking(&b.data, v.Data)
	case "thinking":
		if err := s.appendThinking(&b.signature, &v.Signature); err != nil {
			return err
		}
		s.progress.add(&s.progress.reasoning, v.Thinking)
		return s.appendThinking(&b.data, &v.Thinking)
	default:
		b.kind = "ignored"
	}
	return nil
}

func (s *anthropicReader) appendText(text string) error {
	if s.capture != nil && s.calls != 0 {
		return nil
	}
	if s.capture == nil && len(text)+s.text.Len() > 8<<20 {
		return errInvalid
	}
	s.text.WriteString(s.capture.prefix(text))
	if text != "" && s.emit != nil && s.format == nil {
		s.emit(text)
	}
	return nil
}

func (s *anthropicReader) appendThinking(dest *strings.Builder, text *string) error {
	if text == nil || len(*text)+s.thinkingBytes > 4<<20 {
		return errInvalid
	}
	s.thinkingBytes += len(*text)
	dest.WriteString(*text)
	return nil
}

func (s *anthropicReader) updateUsage(fields map[string]json.RawMessage) error {
	for _, f := range []struct {
		name     string
		dest     **int64
		optional bool
	}{
		{"input_tokens", &s.usage.Input, false}, {"output_tokens", &s.usage.Output, false},
		{"cache_read_input_tokens", &s.usage.CacheRead, true}, {"cache_creation_input_tokens", &s.usage.CacheWrite, true},
	} {
		raw := fields[f.name]
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || n < 0 {
			if f.optional {
				continue
			}
			return errInvalid
		}
		*f.dest = &n
	}
	return nil
}

func (s *anthropicReader) finish(prior *gatewayCallIDs) (model.Message, error) {
	switch s.stop {
	case "tool_use", "end_turn", "stop_sequence":
		if s.stop == "tool_use" && s.calls == 0 || s.format == nil && s.stop != "tool_use" && s.calls > 0 {
			return model.Message{}, errInvalid
		}
	case "max_tokens":
		// Only a later tool start proves the preceding call was complete.
	case "refusal":
		return model.Message{}, errors.New("Anthropic refused the request")
	case "":
		return model.Message{}, errInvalid
	default:
		return model.Message{}, serverFailure(errors.New("Anthropic ended the response with an unrecognized stop reason"))
	}
	m := assistantReply(s.text.String(), s.generationID, s.requestedModel, s.responseModel)
	lastTool := -1
	if s.stop == "max_tokens" {
		m.OutputCut = &model.OutputCut{}
		for i, b := range s.blocks {
			if b.kind == "tool_use" {
				lastTool = i
			}
		}
	}
	for i, b := range s.blocks {
		switch b.kind {
		case "tool_use":
			args := b.data.String()
			if args == "" {
				args = b.initial
			}
			if args == "" {
				args = "{}"
			}
			if s.format != nil {
				if b.data.Len() == 0 {
					args = s.capture.prefix(args)
					if s.capture != nil && b.initialSize > len(args) {
						s.capture.observed = b.initialSize
					}
				}
				m.Content = args
				continue
			}
			if m.OutputCut != nil && (i == lastTool || !strings.HasPrefix(strings.TrimSpace(args), "{") || !validAnthropicJSON(args)) {
				m.OutputCut.Skipped++
				if m.OutputCut.FirstTool == "" {
					m.OutputCut.FirstTool = b.name
				}
				continue
			}
			m.Calls = append(m.Calls, functionCall(b.id, b.name, args, 64))
		case "thinking", "redacted_thinking":
			if m.Anthropic == nil {
				m.Anthropic = &model.AnthropicReplay{}
			}
			m.Anthropic.Blocks = append(m.Anthropic.Blocks, model.ThinkingBlock{Redacted: b.kind == "redacted_thinking", Text: b.data.String(), Signature: b.signature.String()})
		}
	}
	assignReplyCallIDs(m.Calls, prior)
	u := s.usage
	if u.Input != nil || u.CacheRead != nil || u.CacheWrite != nil {
		total := int64(0)
		for _, n := range []*int64{u.Input, u.CacheRead, u.CacheWrite} {
			if n != nil {
				total += min(*n, math.MaxInt64-total)
			}
		}
		u.Input = &total
	}
	if u.Input != nil || u.Output != nil {
		m.Usage = &u
	}
	if m.OutputCut != nil {
		if m.Content == "" && len(m.Calls) == 0 {
			m.Anthropic = nil
		}
		return m, model.ErrOutputLimit
	}
	return m, nil
}
