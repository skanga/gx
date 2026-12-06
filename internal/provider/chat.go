package provider

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"

	"gx/internal/model"
)

var functionToolName = regexp.MustCompile("^[a-zA-Z0-9_.-]{1,128}$")

const maxChatToolCalls = 128
const maxChatArguments = 1 << 20

// Tool argument fragments can end in the middle of JSON. Count nesting on
// the assembled text, including for a length-limited reply.
func exceedsJSONDepth(raw string) bool {
	depth := 0
	var quoted, escaped bool
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if quoted {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				quoted = false
			}
			continue
		}
		switch b {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			if depth > 64 {
				return true
			}
		case '}', ']':
			if depth > 0 {
				depth--
			}
		}
	}
	return false
}

type chatUsage struct {
	OutputDetails json.RawMessage `json:"completion_tokens_details"`
	Details       json.RawMessage `json:"prompt_tokens_details"`
	Input         *int64          `json:"prompt_tokens"`
	Output        *int64          `json:"completion_tokens"`
	Total         *int64          `json:"total_tokens"`
}
type chatUsageState struct {
	cacheRead, cacheWrite, reasoning *int64
	counts                           [3]*int64
	final                            [3]bool
}

// Cache counts are optional metadata. Ignore an invalid detail independently
// so a compatible server can still return its answer and other usage fields.
func cacheDetails(raw json.RawMessage) (read, written *int64) {
	var fields struct {
		Read  json.RawMessage `json:"cached_tokens"`
		Write json.RawMessage `json:"cache_write_tokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return nil, nil
	}
	decode := func(value json.RawMessage) *int64 {
		var n *int64
		if json.Unmarshal(value, &n) != nil || n == nil || *n < 0 {
			return nil
		}
		return n
	}
	return decode(fields.Read), decode(fields.Write)
}

func reasoningDetails(raw json.RawMessage) *int64 {
	var fields struct {
		Reasoning *int64 `json:"reasoning_tokens"`
	}
	if json.Unmarshal(raw, &fields) != nil || fields.Reasoning == nil || *fields.Reasoning < 0 {
		return nil
	}
	return fields.Reasoning
}

func (s *chatUsageState) observe(u chatUsage, final bool) error {
	values := [3]*int64{u.Input, u.Output, u.Total}
	for _, v := range values {
		if v != nil && *v < 0 {
			return errInvalid
		}
	}
	// Some compatible endpoints include thinking tokens only in total_tokens.
	if u.Input != nil && u.Output != nil && u.Total != nil {
		output := *u.Total - *u.Input
		if output < *u.Output {
			return errInvalid
		}
		values[1] = &output
	}
	for i, v := range values {
		if v == nil {
			continue
		}
		prior := s.counts[i]
		if prior != nil && (*v < *prior || s.final[i] && *v != *prior) {
			return errInvalid
		}
		s.counts[i] = v
		s.final[i] = s.final[i] || final
	}
	if reasoning := reasoningDetails(u.OutputDetails); reasoning != nil {
		s.reasoning = reasoning
	}
	input, output, total := s.counts[0], s.counts[1], s.counts[2]
	if read, _ := cacheDetails(u.Details); read != nil && input != nil && *read <= *input {
		s.cacheRead = read
	}
	if total != nil {
		var sum int64
		if input != nil {
			sum = *input
		}
		if output != nil {
			if *output > math.MaxInt64-sum {
				return errInvalid
			}
			sum += *output
		}
		exact := values[0] != nil && values[1] != nil || s.final[0] && s.final[1]
		if values[2] != nil || s.final[2] {
			if *total < sum || exact && *total != sum {
				return errInvalid
			}
		} else if exact && sum < *total {
			return errInvalid
		}
	}
	return nil
}

func (s *stream) chatFinish() error {
	if s.finish == "" {
		return incompleteStream()
	}
	// A skipped index denotes a call with no name. Wait for the finish
	// because later deltas can fill gaps or complete a fragmented name.
	for i, c := range s.calls {
		if i >= len(s.calls) || !functionToolName.MatchString(c.name) || exceedsJSONDepth(c.arguments.String()) {
			return errInvalid
		}
	}
	if s.finish != "length" && (s.finish == "tool_calls") != (len(s.calls) > 0) {
		return errInvalid
	}
	return nil
}

func (s *stream) chatEvent(data string) (bool, error) {
	if data == "[DONE]" {
		return true, s.chatFinish()
	}
	var e struct {
		ID, Model *string
		Usage     *chatUsage
		Error     json.RawMessage
		Choices   []struct {
			Index  int
			Finish string `json:"finish_reason"`
			Delta  json.RawMessage
		}
	}
	if err := decodeStreamEvent(data, &e); err != nil {
		return false, err
	}
	if len(e.Error) > 0 && string(e.Error) != "null" && isContextOverflow(string(e.Error)) {
		return false, model.ErrContextOverflow
	}
	if len(e.Error) > 0 && string(e.Error) != "null" || e.Choices == nil {
		return false, errInvalid
	}
	if e.ID != nil {
		if *e.ID == "" || len(*e.ID) > 256 || s.generationID != "" && s.generationID != *e.ID {
			return false, errInvalid
		}
		s.generationID = *e.ID
	}
	if e.Model != nil && *e.Model != "" {
		if len(*e.Model) > 1024 || s.responseModel != "" && s.responseModel != *e.Model {
			return false, errInvalid
		}
		s.responseModel = *e.Model
	}
	if len(e.Choices) == 0 {
		if s.finish == "" || e.Usage == nil {
			return false, errInvalid
		}
		return false, s.usage.observe(*e.Usage, true)
	}
	if len(e.Choices) != 1 || e.Choices[0].Index != 0 {
		return false, errInvalid
	}
	choice := e.Choices[0]
	var delta struct {
		Reasoning              json.RawMessage
		ReasoningContent       json.RawMessage `json:"reasoning_content"`
		ReasoningDetails       json.RawMessage `json:"reasoning_details"`
		Role, Content, Refusal string
		Legacy                 map[string]*string `json:"function_call"`
		Audio                  json.RawMessage
		Calls                  []struct {
			Index    int
			ID, Type string
			Function struct{ Name, Arguments string }
		} `json:"tool_calls"`
	}
	if len(choice.Delta) == 0 || string(choice.Delta) == "null" || json.Unmarshal(choice.Delta, &delta) != nil {
		return false, errInvalid
	}
	for k, v := range delta.Legacy {
		if k != "name" && k != "arguments" || v != nil && *v != "" {
			return false, errInvalid
		}
	}
	if delta.Role != "" && delta.Role != "assistant" || len(delta.Audio) > 0 && string(delta.Audio) != "null" {
		return false, errInvalid
	}
	if e.Usage != nil {
		if err := s.usage.observe(*e.Usage, s.finish != "" || choice.Finish != ""); err != nil {
			return false, err
		}
	}
	if s.finish != "" {
		if e.Usage == nil || choice.Finish != "" && choice.Finish != s.finish || delta.Content != "" {
			return false, errInvalid
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(choice.Delta, &fields) != nil {
			return false, errInvalid
		}
		for key := range fields {
			switch key {
			case "content", "function_call":
			case "role":
				if delta.Role != "assistant" {
					return false, errInvalid
				}
			default:
				return false, errInvalid
			}
		}
		return false, nil
	}
	before := [2]int{s.chatReasoning.text[0].Len(), s.chatReasoning.text[1].Len()}
	if err := s.chatReasoning.accept([3]json.RawMessage{delta.Reasoning, delta.ReasoningContent, delta.ReasoningDetails}); err != nil {
		return false, err
	}
	for i := range before {
		if text := s.chatReasoning.text[i].String()[before[i]:]; text != "" {
			s.progress.add(&s.progress.reasoning, text)
			break
		}
	}
	if delta.Refusal != "" {
		return false, errInvalid
	}
	if s.text.Len()+len(delta.Content) > 8<<20 {
		return false, errInvalid
	}
	s.appendText(delta.Content)
	if len(delta.Calls) > maxChatToolCalls {
		return false, errInvalid
	}
	indexes := make(map[int]bool, len(delta.Calls))
	for _, part := range delta.Calls {
		if indexes[part.Index] || part.Index < 0 || part.Index >= maxChatToolCalls || part.Type != "" && part.Type != "function" {
			return false, errInvalid
		}
		indexes[part.Index] = true
		c := s.call(part.Index)
		if part.ID != "" && len(part.ID) <= maxToolIDBytes {
			if c.id != "" && part.ID != c.id {
				return false, errInvalid
			}
			c.id = part.ID
		}
		if len(c.name)+len(part.Function.Name) > 128 || c.arguments.Len()+len(part.Function.Arguments) > maxChatArguments {
			return false, errInvalid
		}
		c.name += part.Function.Name
		c.arguments.WriteString(part.Function.Arguments)
		s.progress.add(&s.progress.arguments, part.Function.Arguments)
	}
	switch choice.Finish {
	case "stop", "tool_calls", "length":
		s.finish = choice.Finish
	case "":
	case "content_filter":
		return false, errors.New("provider filtered response")
	default:
		return false, errInvalid
	}
	return false, nil
}
