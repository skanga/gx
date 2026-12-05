package terminal

import (
	"strings"
	"testing"
)

func BenchmarkOpenLongTranscript(b *testing.B) {
	entries := make([]transcriptEntry, 10000)
	for i := range entries {
		entries[i] = transcriptEntry{text: strings.Repeat("A paragraph with **formatted** text. ", 8), assistant: true}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p := transcriptPager{entries: entries, cache: make(map[int][]string), width: 80, follow: true}
		rows := p.viewport(0, 22)
		if len(rows) < 22 {
			b.Fatal("missing rows")
		}
	}
}
