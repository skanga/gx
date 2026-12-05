package session

// These ranges match the script blocks counted by fx. A kana character
// identifies Japanese even in mixed text, followed in priority by Hangul.
func promptLanguage(text string) string {
	between := func(r, low, high rune) bool { return low <= r && r <= high }
	const (
		latin = iota
		cyrillic
		arabic
		hebrew
		devanagari
		thai
		greek
		han
		scriptCount
	)
	var counts [scriptCount]int
	hangul := false
	for _, r := range text {
		switch {
		case between(r, 0x3040, 0x30ff), between(r, 0x31f0, 0x31ff), between(r, 0xff66, 0xff9f):
			return "ja"
		case between(r, 0x1100, 0x11ff), between(r, 0x3130, 0x318f), between(r, 0xa960, 0xa97f), between(r, 0xac00, 0xd7ff):
			hangul = true
		case between(r, 'A', 'Z'), between(r, 'a', 'z'), between(r, 0x00c0, 0x024f) && r != 0x00d7 && r != 0x00f7, between(r, 0x1e00, 0x1eff):
			counts[latin]++
		case between(r, 0x0400, 0x052f), between(r, 0x2de0, 0x2dff), between(r, 0xa640, 0xa69f):
			counts[cyrillic]++
		case between(r, 0x0600, 0x06ff), between(r, 0x0750, 0x077f), between(r, 0x08a0, 0x08ff), between(r, 0xfb50, 0xfdff), between(r, 0xfe70, 0xfeff):
			counts[arabic]++
		case between(r, 0x0590, 0x05ff):
			counts[hebrew]++
		case between(r, 0x0900, 0x097f), between(r, 0xa8e0, 0xa8ff):
			counts[devanagari]++
		case between(r, 0x0e00, 0x0e7f):
			counts[thai]++
		case between(r, 0x0370, 0x03ff), between(r, 0x1f00, 0x1fff):
			counts[greek]++
		case between(r, 0x3400, 0x4dbf), between(r, 0x4e00, 0x9fff), between(r, 0xf900, 0xfaff), between(r, 0x20000, 0x2a6df), between(r, 0x2a700, 0x2ceaf):
			counts[han]++
		}
	}
	if hangul {
		return "ko"
	}
	tags := [...]string{"und-Latn", "und-Cyrl", "und-Arab", "und-Hebr", "und-Deva", "und-Thai", "und-Grek", "und-Hani"}
	best := 0
	tag := ""
	for i, n := range counts {
		if n > best {
			best = n
			tag = tags[i]
		} else if n == best {
			tag = ""
		}
	}
	return tag
}

func (s snapshot) conversationLanguage() string {
	if s.Language != "" {
		return s.Language
	}
	// Older snapshots and forks cut before a prompt derive their language
	// from the newest retained user message with an unambiguous script.
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if m := s.Messages[i]; m.Role == "user" {
			if lang := promptLanguage(m.Content); lang != "" {
				return lang
			}
		}
	}
	return "und"
}
