package terminal

import (
	"bufio"
	"io"
	"strings"
	"testing"
	"time"

	"gx/internal/workspace"
)

// Mirrors the cursor and history cases in fx/tests/e2e/tui-keybindings.test.ts.
func TestHistoryRestoresUnsubmittedDraft(t *testing.T) {
	var c composer
	c.remember("first")
	c.remember("二番目")
	c.set("draft")
	for _, k := range []key{up, up, up, up, down} {
		c.edit(k)
	}
	if string(c.text) != "二番目" {
		t.Fatal(string(c.text))
	}
	c.edit(left)
	c.edit(127)
	if string(c.text) != "二目" {
		t.Fatal(string(c.text))
	}
	c.edit(down)
	if c.cursor != len(c.text) || string(c.text) != "二目" {
		t.Fatal("Down skipped the end of the recalled entry")
	}
	c.edit(down)
	if string(c.text) != "draft" {
		t.Fatal(string(c.text))
	}
	c.edit(home)
	c.edit(del)
	c.edit(end)
	c.edit('!')
	c.edit(left)
	c.edit(21)
	if string(c.text) != "!" || c.cursor != 0 {
		t.Fatal(string(c.text), c.cursor)
	}
}

func TestEmptyHistoryEntryPreservesDraftUntilRestoredAndCleared(t *testing.T) {
	var c composer
	c.remember("earlier")
	c.set("unsent")
	c.edit(up)
	if c.cursor != 0 || string(c.text) != "unsent" {
		t.Fatal("Up skipped the start of the unsent draft")
	}
	c.edit(up)
	c.edit(21)
	if len(c.text) != 0 || !c.hasUnsentDraft() {
		t.Fatal("empty history entry hid the unsent draft")
	}
	c.edit(down)
	c.edit(21)
	if c.hasUnsentDraft() {
		t.Fatal("clearing the restored draft should allow a restart")
	}
}

func TestViewportAndControls(t *testing.T) {
	var c composer
	c.set("012345世界")
	c.edit(left)
	text, back := c.viewport(4)
	if text != "世界" || back != 2 {
		t.Fatal(text, back)
	}
	c.edit(home)
	text, back = c.viewport(4)
	if text != "0123" || back != 4 {
		t.Fatal(text, back)
	}
	if s := clean("+\treturn 5\n\x1b[2J"); s != "+\treturn 5\n�[2J" {
		t.Fatal(s)
	}
}

// The composer must be able to disarm Ctrl+C and Esc even while waiting
// for the end marker of an empty paste.
func TestPasteStartArrivesBeforePayload(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	queue := make(chan inputEvent, 4)
	go readInput(reader, true, queue, nil)
	for _, marker := range []string{"\x1b[200~", "\x1b[201~"} {
		if _, err := io.WriteString(writer, marker); err != nil {
			t.Fatal(err)
		}
		select {
		case ev := <-queue:
			if marker == "\x1b[200~" {
				if !ev.pasteStart || ev.pasted || ev.submit {
					t.Fatalf("unexpected paste start %+v", ev)
				}
			} else if !ev.emptyPaste || ev.pasteStart {
				t.Fatalf("unexpected paste end %+v", ev)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no event for %q", marker)
		}
	}
}

func TestBracketedPasteNeverSubmitsEmbeddedNewlines(t *testing.T) {
	queue := make(chan inputEvent, 80)
	readInput(strings.NewReader("\x1b[200~one\r\ntwo\x03\x1b[201~\x1b[D\r"), true, queue, nil)
	if start := <-queue; !start.pasteStart {
		t.Fatalf("missing paste start: %+v", start)
	}
	ev := <-queue
	if !ev.pasted || ev.line != "one\ntwo" || !ev.pasteSuffixDropped {
		t.Fatalf("unexpected paste event %+v", ev)
	}
	if next := <-queue; !next.eof {
		t.Fatalf("paste suffix delivered as a key: %+v", next)
	}
}

func TestPastePayloadValidation(t *testing.T) {
	for _, test := range []struct{ payload, want, notice string }{
		{"a\x03b\x1b[31m", "ab[31m", ""},
		{"\x01\x02", "", "unsupported bytes"},
		{"\u009b", "", "unsupported bytes"},
		{"a\u009bb", "ab", ""},
		{"truncated \xf0\x9f", "", "unsupported bytes"},
		{"\uFFFD", "\uFFFD", ""},
		{"", "", ""},
		{strings.Repeat("x", pasteLimit+1), "", "local prompt safety limit"},
	} {
		event, err := readPaste(bufio.NewReader(strings.NewReader(test.payload + "\x1b[201~")))
		if err != nil || event.line != test.want || !strings.Contains(event.notice, test.notice) || test.notice == "" && event.notice != "" {
			t.Fatalf("payload length %d: got %q, %q, %v", len(test.payload), event.line, event.notice, err)
		}
	}
}

func TestLargePasteLimitAndAtomicEdits(t *testing.T) {
	var c composer
	half := strings.Repeat("🧪", pasteLimit/8)
	for i := 0; i < 2; i++ {
		if !c.insertPaste(half, true) {
			t.Fatal("paste at limit rejected")
		}
	}
	if c.insertPaste("x", true) {
		t.Fatal("over-limit paste accepted")
	}
	c.edit('x')
	if got := c.expandedDraft(); len(c.pastes) != 2 || got != half+half {
		t.Fatal("edit changed full draft", len(got))
	}
	c.edit(127)
	c.edit(31)
	if c.expandedDraft() != half+half {
		t.Fatal("undo lost pasted text")
	}
	c.edit(redoEdit)
	if c.expandedDraft() != half {
		t.Fatal("redo changed the wrong block")
	}
	c.edit(21)
	c.edit(25)
	if c.expandedDraft() != half {
		t.Fatal("yank lost pasted text")
	}
	c.clear()
	c.insertPaste(strings.Repeat("界", 1000), true)
	if len(c.pastes) != 0 {
		t.Fatal("threshold counted UTF-8 bytes")
	}
	c.clear()
	c.insertPaste("x\n", true)
	c.insertPaste(strings.Repeat("v", 1001), true)
	for _, k := range []key{up, left, right, down, '!'} {
		c.edit(k)
	}
	if c.expandedDraft() != "x\n!"+strings.Repeat("v", 1001) {
		t.Fatal("vertical movement split the label")
	}
}

func TestVerticalMovementRespectsDisplayedCells(t *testing.T) {
	var c composer
	c.setDraft("\tx\n🇺🇸xy\n1234")
	c.edit(up)
	if string(c.text[c.lineStart(c.cursor):c.cursor]) != "🇺🇸xy" {
		t.Fatal(c.cursor)
	}
	c.edit(up)
	if c.cursor != 1 {
		t.Fatal(c.cursor)
	}
	row, back := c.viewport(8)
	if row != "    x" || back != 1 {
		t.Fatal(row, back)
	}
	c.edit(down)
	c.edit(home)
	c.edit(right)
	if string(c.text[c.lineStart(c.cursor):c.cursor]) != "🇺🇸" {
		t.Fatal(c.cursor)
	}
	c.edit(up)
	if c.cursor != 0 {
		t.Fatal(c.cursor)
	}
}

func TestInlineSkillDraft(t *testing.T) {
	var c composer
	for _, text := range []string{`read @"two words/$file`, `read @two\ words/$file`, `/skills $name`, `ignore \$name`} {
		c.set(text)
		if c.inlineStart() != -1 {
			t.Errorf("opened completion in %q", text)
		}
	}
	c.set("α $rev")
	start := c.inlineStart()
	if start != 2 {
		t.Fatalf("completion start %d", start)
	}
	c.inline = &inlineSkills{start: start, matches: []workspace.Skill{{Name: "review", Path: "first"}, {Name: "review", Path: "second"}}}
	c.inlineKey(down)
	c.inlineKey('\r')
	c.edit(home)
	c.edit('β')
	if skills := c.selectedSkills(); len(skills) != 1 || skills[0].Path != "second" || c.bound[0].start != 3 {
		t.Fatal(c.bound)
	}
	c.cursor = 5
	if c.inlineStart() != -1 {
		t.Fatal("completion in middle of draft")
	}
	c.edit(del)
	if len(c.selectedSkills()) != 0 {
		t.Fatal("edited token kept its binding")
	}
}

func TestInlineSkillSuffix(t *testing.T) {
	for _, tc := range []struct{ query, suffix string }{
		{"MAN", "界-review"}, {"", ""}, {"man界-review", ""}, {"metadata", ""},
	} {
		var c composer
		c.set("see $" + tc.query)
		c.inline = &inlineSkills{start: 4, catalog: []workspace.Skill{{Name: "man界-review", Path: "selected", Description: "metadata"}}}
		c.updateInline()
		if got := c.inline.visibleSuffix(1); got != "" || c.inlineKey(right) {
			t.Fatal(tc, got)
		}
		if got := c.inline.visibleSuffix(80); got != tc.suffix {
			t.Fatal(tc, got)
		}
		if tc.suffix == "" {
			continue
		}
		if got := c.inline.visibleSuffix(2); got != "界" {
			t.Fatal(got)
		}
		if !c.inlineKey(right) || len(c.selectedSkills()) != 1 || c.selectedSkills()[0].Path != "selected" {
			t.Fatal(c.bound)
		}
		c.edit(' ')
		if string(c.text) != "see $man界-review " {
			t.Fatal(string(c.text))
		}
		c.edit(' ')
		if string(c.text) != "see $man界-review  " {
			t.Fatal(string(c.text))
		}
	}
}

func TestWordMotionAcrossPunctuationAndBoundSkill(t *testing.T) {
	var c composer
	c.set("e\u0301lan.a_b $code-review  🇺🇸 tail")
	c.bound = []boundSkill{{start: len([]rune("e\u0301lan.a_b ")), skill: workspace.Skill{Name: "code-review"}}}
	c.edit(home)
	for _, want := range []string{"e\u0301lan", "e\u0301lan.a_b", "e\u0301lan.a_b $code-review", "e\u0301lan.a_b $code-review  🇺🇸", string(c.text)} {
		c.edit(wordRight)
		if string(c.text[:c.cursor]) != want {
			t.Fatalf("right: got %q, want %q", c.text[:c.cursor], want)
		}
	}
	for _, want := range []string{"e\u0301lan.a_b $code-review  🇺🇸 ", "e\u0301lan.a_b $code-review  ", "e\u0301lan.a_b ", "e\u0301lan.", ""} {
		c.edit(wordLeft)
		if string(c.text[:c.cursor]) != want {
			t.Fatalf("left: got %q, want %q", c.text[:c.cursor], want)
		}
	}
}

func TestWordKeyReports(t *testing.T) {
	for _, pair := range [][2]string{
		{"\x1bb", "\x1bf"}, {"\x1b[1;3D", "\x1b[1;3C"}, {"\x1b[1;5D", "\x1b[1;5C"},
		{"\x1b[98;3u", "\x1b[102;3u"}, {"\x1b\x1b[D", "\x1b\x1b[C"},
		{"\x1b[57417;5u", "\x1b[57418;5u"}, {"\x1b[27;3;98~", "\x1b[27;3;102~"},
	} {
		queue := make(chan inputEvent, 16)
		readInput(strings.NewReader(pair[0]+pair[1]), true, queue, nil)
		close(queue)
		if a, b := <-queue, <-queue; a.key != wordLeft || b.key != wordRight {
			t.Fatalf("%q: %v %v", pair, a, b)
		}
	}
}

func TestWordDeleteRanges(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		key           key
	}{
		{"αβ.|a_b  next", "αβ.|next", deleteWordRight},
		{"αβ|.  a_b next", "αβ|a_b next", deleteWordRight},
		{"word.é_中--|tail", "word.|tail", deleteWordLeft},
		{"|at start", "|at start", deleteWordLeft},
		{"at end|", "at end|", deleteWordRight},
		{"a👍🏽|b", "a|b", 127},
		{"a|e\u0301b", "a|b", del},
		{"a|🇺🇸b", "a|b", 4},
	} {
		left, right, _ := strings.Cut(tc.before, "|")
		var c composer
		c.set(left + right)
		c.cursor = len([]rune(left))
		c.edit(tc.key)
		if got := string(c.text[:c.cursor]) + "|" + string(c.text[c.cursor:]); got != tc.after {
			t.Errorf("%s: got %s, want %s", tc.before, got, tc.after)
		}
	}
}

func TestDeleteBoundSkillAsWord(t *testing.T) {
	for _, tc := range []struct {
		k      key
		cursor int
		claim  bool
		want   string
	}{
		{deleteWordLeft, 3, false, " next"},
		{deleteWordRight, 3, false, " next"},
		{del, 0, false, "next"},
		{127, 3, false, " next"},
		{deleteWordLeft, 8, false, " next"},
		{deleteWordRight, 0, false, "next"},
		{deleteWordRight, 0, true, " next"},
		{deleteWordLeft, 9, false, "next"},
	} {
		var c composer
		c.set("$co")
		c.inline = &inlineSkills{matches: []workspace.Skill{{Name: "co-pair"}}}
		c.inlineKey('\r')
		if tc.claim {
			c.edit(' ')
		}
		for _, r := range "next" {
			c.edit(key(r))
		}
		c.cursor = tc.cursor
		c.edit(tc.k)
		if string(c.text) != tc.want || len(c.bound) != 0 {
			t.Fatalf("%+v: %q %v", tc, c.text, c.bound)
		}
	}
}

func TestCharacterMotionPreservesGraphemesAndBoundSkills(t *testing.T) {
	var c composer
	c.set("ae\u0301👍🏽$co-pair end")
	c.bound = []boundSkill{{start: 5, skill: workspace.Skill{Name: "co-pair"}, ownsSpace: true}}
	c.edit(home)
	for _, want := range []int{1, 3, 5, 13, 14} {
		c.edit(right)
		if c.cursor != want {
			t.Fatalf("right got %d, want %d", c.cursor, want)
		}
	}
	for _, want := range []int{13, 5, 3, 1, 0} {
		c.edit(left)
		if c.cursor != want {
			t.Fatalf("left got %d, want %d", c.cursor, want)
		}
	}
}

func TestKillYankAtCursor(t *testing.T) {
	var c composer
	c.set("start 世界 end")
	c.cursor = len([]rune("start 世界"))
	c.edit(11)
	c.edit(11) // Cutting nothing retains the last cut.
	c.edit(home)
	c.edit(25)
	if got := string(c.text); got != " endstart 世界" || c.cursor != 4 {
		t.Fatal(got, c.cursor)
	}
	c.edit(21)
	c.edit(end)
	c.edit(25)
	if got := string(c.text); got != "start 世界 end" {
		t.Fatal(got)
	}
}

func TestKillYankSkillLocations(t *testing.T) {
	var c composer
	c.set("pre$two words $third")
	first := boundSkill{start: 3, skill: workspace.Skill{Name: "two words", Path: "first"}, ownsSpace: true}
	second := boundSkill{start: 14, skill: workspace.Skill{Name: "third", Path: "second"}}
	c.bound = []boundSkill{first, second}
	c.cursor = second.start
	c.edit(23)
	if got := string(c.text); got != "pre$third" {
		t.Fatal(got)
	}
	c.edit(home)
	c.edit(25)
	c.edit(25)
	if got := string(c.text); got != "$two words $two words pre$third" {
		t.Fatal(got)
	}
	if len(c.bound) != 3 || c.bound[0].start != 0 || c.bound[1].start != 11 || c.bound[2].start != 25 || c.bound[2].skill.Path != "second" || !c.bound[1].ownsSpace {
		t.Fatal(c.bound)
	}
}

func TestDraftEditReplay(t *testing.T) {
	var c composer
	c.set("one 二 three")
	c.cursor = 5
	c.edit(23)
	c.edit(home)
	c.edit(31)
	if got := string(c.text); got != "one 二 three" || c.cursor != 5 {
		t.Fatal(got, c.cursor)
	}
	c.edit(redoEdit)
	if got := string(c.text); got != "one  three" || c.cursor != 4 {
		t.Fatal(got, c.cursor)
	}
	c.edit(31)
	c.edit('!')
	c.edit(redoEdit)
	if string(c.text) != "one 二! three" {
		t.Fatal(string(c.text))
	}
	c.clear()
	c.edit(31)
	if len(c.text) != 0 {
		t.Fatal("undo crossed drafts")
	}
}

func TestDraftEditLimitsAndSkillBoundary(t *testing.T) {
	var c composer
	for i := 0; i < 101; i++ {
		c.edit('a')
	}
	for i := 0; i < 101; i++ {
		c.edit(31)
	}
	if string(c.text) != "a" {
		t.Fatal(len(c.text))
	}
	c.replaceText(0, 1, []rune(strings.Repeat("界", 350000)), 350000)
	c.edit(31)
	if len(c.text) != 350000 || len(c.edits.entries) != 0 {
		t.Fatal("oversized edit retained")
	}
	c.set("$rev")
	c.inline = &inlineSkills{matches: []workspace.Skill{{Name: "review", Path: "specific"}}}
	c.inlineKey('\r')
	c.edit('!')
	c.edit(31)
	if len(c.selectedSkills()) != 1 {
		t.Fatal(c.bound)
	}
	c.edit(home)
	c.edit(del)
	c.edit(31)
	if len(c.text) != 0 || len(c.bound) != 0 {
		t.Fatal("undo crossed a structured edit")
	}
}

func TestManualCompactionNotice(t *testing.T) {
	if got := manualCompactionNotice("google/gemini-3-flash", true); got != "" {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		raw bool
		key string
	}{{true, "Esc"}, {false, "Ctrl-C"}} {
		got := manualCompactionNotice("gpt-5.4\nmini\x1b[2J", tc.raw)
		if strings.ContainsAny(got, "\n\x1b") || !strings.HasSuffix(got, "Press "+tc.key+" to cancel.") {
			t.Fatal(got)
		}
	}
}

func TestEscapeInputReports(t *testing.T) {
	wire := "\x1b[27u\x1b[27;1:1u\x1b[27;65:2u\x1b[27;129u\x1b[27;193:1u"
	wire += "\x1b[27;1:3u\x1b[<0;5;2m\x1b[M@!!\x1b[201~"
	wire += "\x1bj\x1b[106;3u\x1b[A"
	queue := make(chan inputEvent, 32)
	readInput(strings.NewReader(wire), true, queue, nil)
	for range 5 {
		if ev := <-queue; ev.key != 27 {
			t.Fatalf("wanted Escape, got %+v", ev)
		}
	}
	for range 2 {
		if ev := <-queue; !ev.ignoredKey {
			t.Fatalf("wanted an unbound key, got %+v", ev)
		}
	}
	if ev := <-queue; ev.key != up {
		t.Fatalf("wanted Up, got %+v", ev)
	}
	if ev := <-queue; !ev.eof {
		t.Fatalf("unexpected event %+v", ev)
	}
}

func TestTerminalMouseWheelReports(t *testing.T) {
	wire := "\x1b[<68;1;2M\x1b[<81;10;65536M" // Shift+Up, Ctrl+Down
	wire += "\x1b[M\x60\xff\xe0\x1b[M\x69!!"  // X10 Up, Alt+Down
	wire += "\x1b[<64;0;1M\x1b[<65;1;2m\x1b[<66;1;2M\x1b[<65;1M\x1b[M\x62!!"
	wire += "x"
	queue := make(chan inputEvent, 20)
	readInput(strings.NewReader(wire), true, queue, nil)
	for _, want := range []key{wheelUp, wheelDown, wheelUp, wheelDown, 'x'} {
		if got := <-queue; got.key != want {
			t.Fatalf("got %+v, want key %d", got, want)
		}
	}
	if got := <-queue; !got.eof {
		t.Fatalf("unexpected event %+v", got)
	}
}

func TestBoundSkillDisplayAndCursor(t *testing.T) {
	var c composer
	c.setDraft("$a🇺🇸b $plain\n12345")
	c.bound = []boundSkill{{start: 0, skill: workspace.Skill{Name: "a🇺🇸b", Path: "selected"}}}
	c.cursor = c.bound[0].end()
	if text, back := c.viewport(4); text != "🇺🇸b " || back != 1 {
		t.Fatalf("scrolled skill %q, cursor back %d", text, back)
	}
	c.edit(left)
	if c.cursor != 0 {
		t.Fatal(c.cursor)
	}
	if text, back := c.viewport(3); text != "a🇺🇸" || back != 3 {
		t.Fatalf("clipped skill %q, cursor back %d", text, back)
	}
	c.edit(right)
	c.edit(down)
	if c.cursor-c.lineStart(c.cursor) != 4 {
		t.Fatal("column after skill", c.cursor)
	}
	c.edit(left)
	c.edit(up)
	if c.cursor != 0 {
		t.Fatal("vertical motion landed inside skill", c.cursor)
	}
	if text, _ := c.viewport(40); text != "a🇺🇸b $plain" {
		t.Fatal(text)
	}
}

func TestVerticalMotionKeepsColumnAcrossBoundSkill(t *testing.T) {
	var c composer
	c.setDraft("1234\n$review\nabcdef")
	c.bound = []boundSkill{{start: 5, skill: workspace.Skill{Name: "review"}}}
	c.cursor = 4
	c.edit(down)
	if c.cursor != 5 {
		t.Fatal(c.cursor)
	}
	c.edit(down)
	if c.cursor-c.lineStart(c.cursor) != 4 {
		t.Fatal(c.cursor)
	}
	c.edit(left)
	c.edit(up)
	c.edit(up)
	if c.cursor != 3 {
		t.Fatal(c.cursor)
	}
}

func TestSelectionDirectionAndAtomicEdits(t *testing.T) {
	var c composer
	c.setDraft("ae\u0301z")
	c.edit(left)
	c.edit(selectLeft)
	if start, end := c.selectedRange(); start != 1 || end != 3 {
		t.Fatalf("selected %d:%d", start, end)
	}
	c.edit(right)
	if c.cursor != 3 || c.selecting {
		t.Fatal("right failed to collapse selection", c.cursor)
	}
	c.edit(selectLeft)
	c.insertPaste("paste", false)
	if got := string(c.text); got != "apastez" {
		t.Fatal(got)
	}
	c.edit(31)
	if got := string(c.text); got != "ae\u0301z" {
		t.Fatal(got)
	}

	c.setDraft("")
	pasted := strings.Repeat("wide", 300)
	c.insertPaste(pasted, true)
	c.edit(selectLeft)
	c.edit(23)
	if len(c.text) != 0 {
		t.Fatal("cut left a partial paste block")
	}
	c.edit(25)
	if c.expandedDraft() != pasted {
		t.Fatal("yank lost the paste block")
	}
}

func TestVerticalSelectionSkipsHistory(t *testing.T) {
	var c composer
	c.remember("previous")
	c.setDraft("abcdef")
	c.layoutDraft(6, 4)
	c.edit(selectUp)
	c.edit(selectUp)
	if start, end := c.selectedRange(); start != 2 || end != 6 || c.index != len(c.history) {
		t.Fatalf("range %d:%d, history %d", start, end, c.index)
	}
	c.edit(del)
	if string(c.text) != "ab" {
		t.Fatal(string(c.text))
	}
}

func TestParagraphBoundaries(t *testing.T) {
	var c composer
	c.setDraft("a\nb\n \t\nc\n\nd")
	for _, tc := range []struct{ at, prev, next int }{
		{0, 0, 7}, {2, 0, 7}, {4, 0, 7}, {6, 0, 7},
		{7, 0, 10}, {8, 7, 10}, {9, 7, 10}, {10, 7, 11}, {11, 10, 11},
	} {
		c.cursor = tc.at
		if prev, next := c.paragraphBoundary(paragraphUp), c.paragraphBoundary(paragraphDown); prev != tc.prev || next != tc.next {
			t.Errorf("from %d got (%d,%d), want (%d,%d)", tc.at, prev, next, tc.prev, tc.next)
		}
	}
}

func TestCutsStayOnLogicalLine(t *testing.T) {
	var c composer
	c.setDraft("alpha\nbeta\tword")
	c.edit(23)
	if string(c.text) != "alpha\nbeta\t" {
		t.Fatal(string(c.text))
	}
	c.edit(23)
	c.edit(23)
	if string(c.text) != "alpha\n" {
		t.Fatal(string(c.text))
	}
	c.edit(21)
	c.edit('X')
	if string(c.text) != "alphaX" {
		t.Fatal(string(c.text))
	}
	c.edit(25)
	if string(c.text) != "alphaX\n" {
		t.Fatal(string(c.text))
	}
}

func TestSharedRecallKeepsDraftWhileOtherAgentSubmits(t *testing.T) {
	var parent, child composer
	for i := 1; i <= 100; i++ {
		parent.remember(strings.Repeat("a", i))
	}
	child.followHistory(&parent, 0)
	parent.set("unfinished")
	parent.edit(home)
	parent.edit(up)
	if parent.index != 99 {
		t.Fatalf("recall index %d", parent.index)
	}
	child.set("child input")
	dropped := child.remember(child.expandedDraft())
	parent.followHistory(&child, dropped)
	if parent.index != 98 || parent.expandedDraft() != strings.Repeat("a", 100) {
		t.Fatal("lost the selected prompt after eviction")
	}
	parent.edit(down)
	if parent.expandedDraft() != "child input" {
		t.Fatal("missing child prompt")
	}
	parent.edit(down)
	if parent.expandedDraft() != "unfinished" || child.expandedDraft() != "" {
		t.Fatal("draft crossed agent screens")
	}
}
