package terminal

import (
	"slices"
	"strings"
	"testing"
)

// Ranking fixtures from fx's file_index.zig, with the worse path first.
func TestFilePickerOrder(t *testing.T) {
	for _, tt := range []struct{ query, worse, better string }{
		{"src/core/main.zig", "other/src/core/main.zig", "src/core/main.zig"},
		{"main.zig", "src/main.zig.backup", "src/main.zig"},
		{"core", "core/guide.txt", "docs/core-guide.txt"},
		{"scm", "src/core/main.zig", "misc/scattered/memo.zig"},
		{"wid", "src/xwidget.zig", "src/widgetx.zig"},
		{"ab", "a/x/b", "x/a/b"},
		{"id", "src/xxidxx.zig", "src/xidxxx.zig"},
		{"abc", "src/axbyc.zig", "src/abczz.zig"},
		{"abc", "src/axxxbxc.zig", "src/axbxczz.zig"},
		{"abc", "src/abc-long-name.txt", "src/abc.txt"},
		{"stat", "scripts/test-matrix.ts", "src/test-stat.zig"},
		{"index", "src/ui/inline_dex_view.zig", "src/core/workspace/file_index.zig"},
		{"file_index", "bench/file_index_bench.zig", "src/core/workspace/file_index.zig"},
		{"vercle", "packages/vercel-error.ts", "docs/vercel-json/clean-urls.mdx"},
		{"abcd", "src/ab/cd.ts", "src/x/ab-cd.ts"},
		{"comp", "src/components/card.tsx", "src/use-comparison.ts"},
		{"abcd", "ab/x/cd.ts", "zz/x-a-b-c-d.ts"},
	} {
		m := newFileMatcher(tt.query)
		r := fileResult{picker: &filePicker{query: fileQuery{name: tt.query}}}
		for _, p := range []string{tt.worse, tt.better} {
			s, _, ok := m.score(p, false)
			if !ok {
				t.Fatalf("%q should match %q", tt.query, p)
			}
			r.add(fileMatch{path: p, score: s})
		}
		if r.matches[0].path != tt.better {
			t.Errorf("%q: want %s first, got %v", tt.query, tt.better, r.matches)
		}
	}
}

func TestFilePickerMatchSpans(t *testing.T) {
	for _, tt := range []struct {
		path, query string
		spans       []highlightSpan
	}{
		{"src/test-stat.zig", "stat", []highlightSpan{{9, 13}}},
		{"docs/vercel-json/clean-urls.mdx", "vercle", []highlightSpan{{5, 8}, {17, 20}}},
		{"cafe\u0301.txt", "ce", []highlightSpan{{0, 1}, {3, 6}}},
		{"Kelvin", "klv", []highlightSpan{{0, 3}, {4, 6}}},
		{strings.Repeat("a", 2000), strings.Repeat("a", 100), []highlightSpan{{0, 100}}},
	} {
		m := newFileMatcher(tt.query)
		score, spans, ok := m.score(tt.path, true)
		plain, _, _ := m.score(tt.path, false)
		if !ok || score != plain || !slices.Equal(spans, tt.spans) {
			t.Errorf("%q: got score %v, spans %v", tt.query, score, spans)
		}
	}
}

// Enumerate every placement in short paths independently of the DP, including
// paths where adjacent and gapped matches lead to the same final character.
func TestAlignmentAgainstAllShortPlacements(t *testing.T) {
	var visit func(string)
	visit = func(text string) {
		if text != "" {
			letters := make([]fileLetter, len(text))
			prev := byte('/')
			for i, r := range text {
				class := pathClass(r)
				letters[i] = fileLetter{foldedLetter(r), pathBonus(prev, class), i}
				prev = class
			}
			base := strings.LastIndexByte(text, '/') + 1
			for _, bounds := range [][2]int{{0, 0}, {base, base}, {0, base}} {
				start, endMin := bounds[0], bounds[1]
				expected := map[string]fileScore{}
				for mask := 1; mask < 1<<len(text); mask++ {
					var query []rune
					first, last, quality, run := -1, -1, 0, 0
					for i, letter := range letters {
						if mask&(1<<i) == 0 {
							continue
						}
						query = append(query, letter.fold)
						bonus := letter.bonus
						switch {
						case first < 0:
							first = i
							run = bonus
							quality = 16 + 2*bonus
						case last+1 == i:
							if bonus >= 8 && bonus > run {
								run = bonus
							}
							quality += 16 + max(4, run, bonus)
						default:
							run = bonus
							quality += 16 + bonus - (i - last) - 1
						}
						last = i
					}
					if first < start || last < endMin {
						continue
					}
					key := string(query)
					score := fileScore{quality: quality, first: first - start}
					if old, ok := expected[key]; !ok || score.compare(old) < 0 {
						expected[key] = score
					}
				}
				for query, want := range expected {
					m := newFileMatcher(query)
					m.letters = letters
					got, ok := m.align(start, endMin)
					if !ok || got != want {
						t.Fatalf("%q with %q in %v: got %v, want %v", text, query, bounds, got, want)
					}
				}
			}
		}
		if len(text) < 4 {
			for _, r := range "aAb/-1" {
				visit(text + string(r))
			}
		}
	}
	visit("")
}
