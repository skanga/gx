package profile

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
)

// Settings iteration order is visible in config list and grouped gets. Use the
// original document to order surviving members, appending newly added keys.
func encodeSettings(original []byte, doc map[string]any) ([]byte, error) {
	if original == nil {
		return json.Marshal(doc)
	}
	d := json.NewDecoder(bytes.NewReader(original))
	d.UseNumber()
	var out bytes.Buffer
	var write func(any) error
	appendJSON := func(value any) error {
		data, err := json.Marshal(value)
		if err == nil {
			out.Write(data)
		}
		return err
	}
	write = func(value any) error {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'):
			obj, ok := value.(map[string]any)
			seen := map[string]bool{}
			if ok {
				out.WriteByte('{')
			}
			member := func(key string) {
				if len(seen) != 0 {
					out.WriteByte(',')
				}
				encoded, _ := json.Marshal(key)
				out.Write(encoded)
				out.WriteByte(':')
				seen[key] = true
			}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return err
				}
				key := k.(string)
				v, exists := obj[key]
				if !exists {
					var skipped json.RawMessage
					if err := d.Decode(&skipped); err != nil {
						return err
					}
					continue
				}
				member(key)
				if err := write(v); err != nil {
					return err
				}
			}
			if _, err := d.Token(); err != nil {
				return err
			}
			if ok {
				for _, key := range slices.Sorted(maps.Keys(obj)) {
					if seen[key] {
						continue
					}
					member(key)
					if err := appendJSON(obj[key]); err != nil {
						return err
					}
				}
				out.WriteByte('}')
				return nil
			}
		case json.Delim('['):
			items, ok := value.([]any)
			if ok {
				out.WriteByte('[')
			}
			i := 0
			for d.More() {
				if i < len(items) {
					if i > 0 {
						out.WriteByte(',')
					}
					if err := write(items[i]); err != nil {
						return err
					}
				} else {
					var skipped json.RawMessage
					if err := d.Decode(&skipped); err != nil {
						return err
					}
				}
				i++
			}
			if _, err := d.Token(); err != nil {
				return err
			}
			if ok {
				for ; i < len(items); i++ {
					if i > 0 {
						out.WriteByte(',')
					}
					if err := appendJSON(items[i]); err != nil {
						return err
					}
				}
				out.WriteByte(']')
				return nil
			}
		}
		return appendJSON(value)
	}
	if err := write(doc); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
