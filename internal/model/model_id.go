package model

import (
	"strings"
	"unicode/utf8"
)

// ValidModelID checks the durable model name accepted in session preferences.
func ValidModelID(id string) bool {
	return id != "" && len(id) <= 1024 && utf8.ValidString(id) && strings.Trim(id, " \t\r\n") == id && strings.IndexFunc(id, func(r rune) bool { return r < 32 || r == 127 }) < 0
}
