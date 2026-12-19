package jsonwire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// DurableText is the string-or-base64 representation used by fx session journals.
type DurableText string

func (t DurableText) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(t)) {
		return json.Marshal(string(t))
	}
	return json.Marshal(struct {
		Encoding string `json:"encoding"`
		Data     []byte `json:"data"`
	}{"base64", []byte(t)})
}

func (t *DurableText) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, (*string)(t))
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	// fx requires these keys in writer order and rejects alternate encodings
	// of valid UTF-8. A map would discard order and duplicate keys.
	invalid := errors.New("invalid durable text")
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return invalid
	}
	var encoding, data string
	key, err := d.Token()
	if err != nil || key != "encoding" || d.Decode(&encoding) != nil || encoding != "base64" {
		return invalid
	}
	key, err = d.Token()
	if err != nil || key != "data" || d.Decode(&data) != nil || d.More() {
		return invalid
	}
	b, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || utf8.Valid(b) || base64.StdEncoding.EncodeToString(b) != data {
		return invalid
	}
	*t = DurableText(b)
	return nil
}
