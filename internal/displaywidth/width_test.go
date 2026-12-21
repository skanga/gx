package displaywidth

import "testing"

func TestTerminalDisplayUnits(t *testing.T) {
	for _, tc := range []struct {
		text   string
		width  int
		prefix string
	}{
		{"a😀b", 4, "a"},
		{"e\u0301中", 3, "e\u0301"},
		{"a\u00adb", 3, "a\u00ad"},
		{"👩🏽‍💻!", 3, "👩🏽‍💻"},
		{"©︎!", 2, "©︎!"},
		{"©️!", 3, "©️"},
		{"#️⃣!", 3, "#️⃣"},
		{"🇨🇦!", 3, "🇨🇦"},
		{"\x00\tX", 1, "\x00\tX"},
		{"🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f!", 3, "🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f"},
	} {
		if got := Width(tc.text); got != tc.width {
			t.Errorf("Width(%q) = %d, want %d", tc.text, got, tc.width)
		}
		if got := Prefix(tc.text, 2); got != tc.prefix {
			t.Errorf("Prefix(%q, 2) = %q, want %q", tc.text, got, tc.prefix)
		}
	}
}
