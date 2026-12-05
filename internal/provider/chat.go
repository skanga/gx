package provider

import (
	"encoding/json"
	"errors"
	"math"

	"gx/internal/model"
)

type chatUsage struct {
	Details json.RawMessage `json:"prompt_tokens_details"`
	Input   *int64          `json:"prompt_tokens"`
	Output  *int64          `json:"completion_tokens"`
	Total   *int64          `json:"total_tokens"`
}
type chatUsageState struct {
	cacheRead, cacheWrite *int64
	counts                [3]*int64
	final                 [3]bool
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
	if s.finish == "length" {
		return nil
	}
	if (s.finish == "tool_calls") != (len(s.calls) > 0) {
		return errInvalid
	}
	return nil
}

func (s *stream) chatEvent(data string) (bool, error) {
	if data == "[DONE]" {
		return true, s.chatFinish()
	}
	var e struct {
		Usage   *chatUsage
		Error   json.RawMessage
		Choices []struct {
			Index  int
			Finish string `json:"finish_reason"`
			Delta  json.RawMessage
		}
	}
	if json.Unmarshal([]byte(data), &e) != nil {
		return false, errInvalid
	}
	if len(e.Error) > 0 && string(e.Error) != "null" && isContextOverflow(string(e.Error)) {
		return false, model.ErrContextOverflow
	}
	if len(e.Error) > 0 && string(e.Error) != "null" || e.Choices == nil {
		return false, errInvalid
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
	if delta.Refusal != "" {
		return false, errInvalid
	}
	s.appendText(delta.Content)
	indexes := make(map[int]bool, len(delta.Calls))
	for _, part := range delta.Calls {
		if indexes[part.Index] || part.Index < 0 || part.Type != "" && part.Type != "function" {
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
		c.name += part.Function.Name
		c.arguments.WriteString(part.Function.Arguments)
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
