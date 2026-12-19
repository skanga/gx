package jsonwire

import (
	"encoding/json"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// encoding/json replaces invalid Unicode with U+FFFD. Verify the original text
// before decoding so a malformed message cannot be delivered with different content.
func Valid(data []byte) bool {
	if !json.Valid(data) || !utf8.Valid(data) {
		return false
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if data[i] != 'u' {
			continue
		}
		v, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		i += 4
		if !utf16.IsSurrogate(rune(v)) {
			continue
		}
		if v > 0xdbff || len(data) < i+7 || string(data[i+1:i+3]) != `\u` {
			return false
		}
		next, err := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
		if err != nil || next < 0xdc00 || next > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}
