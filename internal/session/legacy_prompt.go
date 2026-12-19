package session

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

type invalidPromptError int

func (n invalidPromptError) Error() string {
	return fmt.Sprintf("events.jsonl turn %d has a prompt that is not valid UTF-8, which the current format can't keep", int(n))
}

func (invalidPromptError) Unwrap() error { return ErrInvalidSessionFormat }

// fx's read-only session display quotes historical prompts while retaining
// their original bytes. Escape JSON syntax in each valid run independently.
func (u TurnUser) MarshalJSON() ([]byte, error) {
	type plain TurnUser
	if utf8.ValidString(u.Text) {
		return json.Marshal(plain(u))
	}
	out := []byte(`{"text":"`)
	appendText := func(text string) {
		part, _ := json.Marshal(text)
		out = append(out, part[1:len(part)-1]...)
	}
	start := 0
	for i, r := range u.Text {
		if r == utf8.RuneError {
			if _, size := utf8.DecodeRuneInString(u.Text[i:]); size == 1 {
				appendText(u.Text[start:i])
				out = append(out, u.Text[i])
				start = i + 1
			}
		}
	}
	appendText(u.Text[start:])
	out = append(out, `","images":`...)
	images, err := json.Marshal(u.Images)
	if err != nil {
		return nil, err
	}
	out = append(out, images...)
	return append(out, '}'), nil
}
