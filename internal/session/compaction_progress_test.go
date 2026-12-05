package session

import "testing"

func TestCompactionNotesAcrossChunks(t *testing.T) {
	const reply = "T1–T5: shared\n**T5–T7:** another\nT4: duplicate\n## Facts:\nRules of the session:\nEarlier: folded"
	for split := 0; split <= len(reply); split++ {
		n := CompactionNotes{first: 4, tools: make([]bool, 3), fold: true, sections: map[string]bool{}}
		n.Feed(reply[:split])
		got := n.Feed(reply[split:])
		if got != 66 || n.covered != 3 {
			t.Fatalf("split %d: got %d%%, covered %d", split, got, n.covered)
		}
	}
}
