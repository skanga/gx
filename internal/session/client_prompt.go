package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const MaxClientPromptBytes = 64 << 10

var ErrInvalidClientPrompt = errors.New("Session client system prompt could not be restored")

type clientPrompt string

// DecodeClientText rejects invalid Unicode before encoding/json can replace it.
func DecodeClientText(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || raw[0] != '"' || !utf8.Valid(raw) || json.Unmarshal(raw, &value) != nil || strings.IndexByte(value, 0) >= 0 {
		return "", false
	}
	if strings.ContainsRune(value, utf8.RuneError) {
		for i := 0; i < len(raw); i++ {
			if raw[i] != '\\' {
				continue
			}
			i++
			if raw[i] != 'u' {
				continue
			}
			v, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
			i += 4
			if !utf16.IsSurrogate(rune(v)) {
				continue
			}
			if v > 0xdbff || !bytes.HasPrefix(raw[i+1:], []byte(`\u`)) || i+7 > len(raw) {
				return "", false
			}
			low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return "", false
			}
			i += 6
		}
	}
	return value, true
}

func (p *clientPrompt) UnmarshalJSON(raw []byte) error {
	text, ok := DecodeClientText(raw)
	if !ok || strings.Trim(text, " \t\r\n") == "" || len(text) > MaxClientPromptBytes {
		return ErrInvalidClientPrompt
	}
	*p = clientPrompt(text)
	return nil
}

func (s *Session) ClientPrompt() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.state.ClientPrompt)
}

func (s *Session) SetClientPrompt(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.ClientPrompt = clientPrompt(text)
	return s.saveMetadata(next)
}
