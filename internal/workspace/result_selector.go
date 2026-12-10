package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"gx/internal/model"
)

// ResultSelector identifies saved session output without opening it.
type ResultSelector struct {
	Phrases []string        `json:"-"`
	Search  json.RawMessage `json:"search"`
	Handle  string
	Query   string
	Start   *uint64 `json:"start_byte"`
	Count   *uint64 `json:"byte_count"`
}

// ParseResultSelector decodes the arguments of a saved output read or search.
func ParseResultSelector(call model.Call) (*ResultSelector, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		return nil, errors.New("expected an object for read_tool_result")
	}
	raw := []byte(call.Arguments)
	if nested, ok := args["request"]; ok {
		raw = nested
		var encoded string
		if json.Unmarshal(nested, &encoded) == nil {
			raw = []byte(encoded)
		}
	}
	var req ResultSelector
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return nil, err
	}
	req.Handle = strings.TrimSpace(req.Handle)
	if strings.HasPrefix(req.Handle, "image-result-") && !strings.HasSuffix(req.Handle, ".txt") {
		req.Handle += ".txt"
	}

	if req.Search != nil {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		if h := fields["handle"]; h != nil && string(h) != "null" {
			return nil, errors.New("search takes no handle; use query to find text inside one handle")
		}
		var phrase string
		if json.Unmarshal(req.Search, &phrase) == nil {
			req.Phrases = []string{phrase}
		} else if json.Unmarshal(req.Search, &req.Phrases) != nil {
			req.Phrases = nil
		}
		valid := len(req.Phrases) >= 1 && len(req.Phrases) <= 3
		for _, p := range req.Phrases {
			if strings.TrimSpace(p) == "" {
				valid = false
			}
		}
		if !valid {
			return nil, errors.New("search requires one to three nonempty strings")
		}
	} else if req.Handle == "" || (req.Start != nil && *req.Start == 0) || (req.Count != nil && *req.Count == 0) {
		return nil, errors.New("read_tool_result requires a handle and positive byte positions")
	}
	return &req, nil
}
